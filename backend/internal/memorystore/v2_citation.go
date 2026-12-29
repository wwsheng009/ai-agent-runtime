package memorystore

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

// CitationGuidance also applies to successful reads with no automatic recall.
const CitationGuidance = `If you relied on project memory, append one private footer after the final answer: <agent-memory-citation><entry id="ID"/></agent-memory-citation>. Use one entry per exact id from the injected context or a successful memory_read. The runtime removes the footer. Omit it if unused.`

type CitationResult struct {
	CleanText string
	Cited     []string
	Invalid   []string
	ParseErr  string
	HasBlock  bool
}

type AnswerExposureInput struct {
	Answer      string
	SessionID   string
	TurnID      string
	MessageID   string
	InjectedIDs []string
	// CoreInjectedIDs contains synthetic Core identities exposed in the
	// context. They share the citation allowlist but are written only to the
	// dedicated memory_core_usage ledger, never memory_usage.
	CoreInjectedIDs []string
	ReadIDs         []string
	// ReadUsageRecorded is set when memory_read already wrote UsageRead rows
	// for ReadIDs. The ids still participate in the citation allowlist and
	// injected_only exclusion, but are not counted twice.
	ReadUsageRecorded bool
}

// ParseMemoryCitations strips hidden citation blocks from the user-visible
// answer and extracts only explicitly cited ids that are present in the
// caller-provided allowlist.
func ParseMemoryCitations(answer string, allowedIDs []string) CitationResult {
	result := CitationResult{CleanText: answer}
	if !strings.Contains(answer, "<") {
		return result
	}
	allowed := make(map[string]struct{}, len(allowedIDs))
	for _, id := range allowedIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			allowed[id] = struct{}{}
		}
	}
	var filter CitationFilter
	clean := filter.scan(answer, func(block string) {
		result.HasBlock = true
		if !result.parseEntries(block, allowed) {
			result.ParseErr = "malformed citation block"
		}
	})
	if filter.depth > 0 {
		result.HasBlock = true
		result.ParseErr = "unclosed citation block"
	}
	if result.HasBlock {
		result.CleanText = strings.TrimSpace(clean + filter.Finish())
	}
	if result.ParseErr != "" {
		// A partial footer invalidates the attempt as a whole. Keep every
		// injected id eligible for exposure accounting, never citation credit.
		result.Cited = nil
	}
	return result
}

// Only direct entry elements with an explicit id count. Text, comments and
// attributes such as data-id cannot establish usage.
func (r *CitationResult) parseEntries(block string, allowed map[string]struct{}) bool {
	decoder := xml.NewDecoder(strings.NewReader(block))
	token, err := decoder.Token()
	root, ok := token.(xml.StartElement)
	if err != nil || !ok || root.Name.Space != "" || !strings.EqualFold(root.Name.Local, citationElement) {
		return false
	}
	// Walk even the subtrees of ignored elements. A second envelope anywhere
	// inside the first one invalidates the whole answer's citation credit.
	for depth := 1; depth > 0; {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		if _, end := token.(xml.EndElement); end {
			depth--
			continue
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		if strings.EqualFold(start.Name.Local, citationElement) {
			return false
		}
		depth++
		if depth != 2 || start.Name.Space != "" || !strings.EqualFold(start.Name.Local, "entry") {
			continue
		}
		var id string
		var seenID bool
		for _, attr := range start.Attr {
			if attr.Name.Space == "" && strings.EqualFold(attr.Name.Local, "id") {
				if seenID {
					return false
				}
				seenID = true
				id = strings.TrimSpace(attr.Value)
			}
		}
		if id == "" {
			continue
		}
		if _, ok := allowed[id]; ok {
			r.Cited = appendUniqueCitationID(r.Cited, id)
		} else {
			r.Invalid = appendUniqueCitationID(r.Invalid, id)
		}
	}
	_, err = decoder.Token()
	return err == io.EOF
}

// RecordAnswerExposure applies the citation contract without blocking the
// answer path. Ordinary cited/read ids update memory_usage and ordinary
// use_count; Core ids are routed to memory_core_usage and never enter
// memory_usage. All other allowed injected ids are recorded as injected_only
// exposure. When parsing fails, every injected id is recorded as
// injected_only.
func (s *Store) RecordAnswerExposure(ctx context.Context, input AnswerExposureInput) (CitationResult, error) {
	if s == nil {
		return CitationResult{CleanText: input.Answer}, fmt.Errorf("memorystore: store is nil")
	}
	allowed := append([]string(nil), input.InjectedIDs...)
	allowed = append(allowed, input.CoreInjectedIDs...)
	allowed = append(allowed, input.ReadIDs...)
	result := ParseMemoryCitations(input.Answer, allowed)
	if strings.TrimSpace(input.SessionID) == "" {
		return result, fmt.Errorf("memorystore: exposure session id is required")
	}
	coreIDs := make(map[string]struct{}, len(input.CoreInjectedIDs))
	for _, id := range input.CoreInjectedIDs {
		if id = strings.TrimSpace(id); id != "" {
			coreIDs[id] = struct{}{}
		}
	}
	cited := make(map[string]struct{}, len(result.Cited))
	for _, id := range result.Cited {
		cited[id] = struct{}{}
	}
	read := make(map[string]struct{}, len(input.ReadIDs))
	for _, id := range input.ReadIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			read[id] = struct{}{}
		}
	}
	exposed := make([]string, 0, len(input.InjectedIDs)+len(input.CoreInjectedIDs))
	for _, id := range append(append([]string(nil), input.InjectedIDs...), input.CoreInjectedIDs...) {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := cited[id]; ok {
			continue
		}
		if _, ok := read[id]; ok {
			continue
		}
		exposed = appendUniqueCitationID(exposed, id)
	}
	memoryExposed, coreExposed := partitionCoreExposureIDs(exposed, coreIDs)
	if len(memoryExposed) > 0 {
		if _, err := s.RecordExposure(ctx, Exposure{
			MemoryIDs: memoryExposed, SessionID: input.SessionID, TurnID: input.TurnID,
			MessageID: input.MessageID, UseKind: UsageInjectedOnly,
		}); err != nil {
			return result, err
		}
	}
	if len(coreExposed) > 0 {
		if _, err := s.RecordCoreExposure(ctx, CoreExposure{
			CoreIDs: coreExposed, SessionID: input.SessionID, TurnID: input.TurnID,
			MessageID: input.MessageID, UseKind: UsageInjectedOnly,
		}); err != nil {
			return result, err
		}
	}
	if result.ParseErr == "" && len(result.Cited) > 0 {
		memoryCited, coreCited := partitionCoreExposureIDs(result.Cited, coreIDs)
		if len(memoryCited) > 0 {
			if _, err := s.RecordExposure(ctx, Exposure{
				MemoryIDs: memoryCited, SessionID: input.SessionID, TurnID: input.TurnID,
				MessageID: input.MessageID, UseKind: UsageCited,
			}); err != nil {
				return result, err
			}
		}
		if len(coreCited) > 0 {
			if _, err := s.RecordCoreExposure(ctx, CoreExposure{
				CoreIDs: coreCited, SessionID: input.SessionID, TurnID: input.TurnID,
				MessageID: input.MessageID, UseKind: UsageCited,
			}); err != nil {
				return result, err
			}
		}
	}
	if len(input.ReadIDs) > 0 && !input.ReadUsageRecorded {
		memoryRead, coreRead := partitionCoreExposureIDs(input.ReadIDs, coreIDs)
		if len(memoryRead) > 0 {
			if _, err := s.RecordExposure(ctx, Exposure{
				MemoryIDs: memoryRead, SessionID: input.SessionID, TurnID: input.TurnID,
				MessageID: input.MessageID, UseKind: UsageRead,
			}); err != nil {
				return result, err
			}
		}
		if len(coreRead) > 0 {
			if _, err := s.RecordCoreExposure(ctx, CoreExposure{
				CoreIDs: coreRead, SessionID: input.SessionID, TurnID: input.TurnID,
				MessageID: input.MessageID, UseKind: UsageRead,
			}); err != nil {
				return result, err
			}
		}
	}
	return result, nil
}

func partitionCoreExposureIDs(ids []string, coreIDs map[string]struct{}) ([]string, []string) {
	memoryIDs := make([]string, 0, len(ids))
	identifiedCoreIDs := make([]string, 0, len(ids))
	seenMemory := make(map[string]struct{}, len(ids))
	seenCore := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, isCore := coreIDs[id]; isCore {
			if _, exists := seenCore[id]; !exists {
				seenCore[id] = struct{}{}
				identifiedCoreIDs = append(identifiedCoreIDs, id)
			}
			continue
		}
		if _, exists := seenMemory[id]; !exists {
			seenMemory[id] = struct{}{}
			memoryIDs = append(memoryIDs, id)
		}
	}
	return memoryIDs, identifiedCoreIDs
}

func appendUniqueCitationID(items []string, value string) []string {
	for _, item := range items {
		if item == value {
			return items
		}
	}
	return append(items, value)
}
