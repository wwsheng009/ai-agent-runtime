package providerops

import "strings"

// ProtocolEvidence 是单个模型经真实补全请求验证后的协议结论。
// 它独立于 model_cards.yaml：协议支持以实际探测为准，模型卡只补充能力信息
// 或在探测无法定性时作为回退提示。
type ProtocolEvidence struct {
	Model       string   `json:"model"`
	Supported   []string `json:"supported,omitempty"`
	Unsupported []string `json:"unsupported,omitempty"`
	Unknown     []string `json:"unknown,omitempty"`
}

// Supports 判断模型是否经实测确认支持某运行时协议。
func (e ProtocolEvidence) Supports(protocol string) bool {
	protocol = normalizeEvidenceProtocol(protocol)
	return protocol != "" && containsFoldString(e.Supported, protocol)
}

// HasSupported 判断模型是否有任何实测支持的协议。
func (e ProtocolEvidence) HasSupported() bool {
	return len(e.Supported) > 0
}

// HasUnknown 判断模型是否存在无法定性的探测结论。
func (e ProtocolEvidence) HasUnknown() bool {
	return len(e.Unknown) > 0
}

// AllTestedUnsupported 表示所有已探测协议都被网关明确拒绝（没有正向或
// 无法定性结论），调用方可将该模型从自动合并中排除。
func (e ProtocolEvidence) AllTestedUnsupported() bool {
	return len(e.Supported) == 0 && len(e.Unknown) == 0 && len(e.Unsupported) > 0
}

func protocolEvidenceFromProbeMatrix(matrix []ModelProbeMatrix) map[string]ProtocolEvidence {
	out := make(map[string]ProtocolEvidence, len(matrix))
	for _, entry := range matrix {
		modelID := strings.TrimSpace(entry.Model)
		if modelID == "" {
			continue
		}
		key := strings.ToLower(modelID)
		evidence := out[key]
		if evidence.Model == "" {
			evidence.Model = modelID
		}
		for _, probe := range entry.Probes {
			protocol := normalizeEvidenceProtocol(probe.Protocol)
			if protocol == "" {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(probe.Verdict)) {
			case string(probeVerdictSupported):
				evidence.Supported = appendUniqueProtocol(evidence.Supported, protocol)
			case string(probeVerdictUnsupported):
				evidence.Unsupported = appendUniqueProtocol(evidence.Unsupported, protocol)
			default:
				evidence.Unknown = appendUniqueProtocol(evidence.Unknown, protocol)
			}
		}
		out[key] = evidence
	}
	return out
}

func protocolEvidenceForModel(evidence map[string]ProtocolEvidence, modelID string) (ProtocolEvidence, bool) {
	if len(evidence) == 0 {
		return ProtocolEvidence{}, false
	}
	item, ok := evidence[strings.ToLower(strings.TrimSpace(modelID))]
	return item, ok
}

func normalizeEvidenceProtocol(protocol string) string {
	protocol = RuntimeProtocolForLoginProtocol(strings.TrimSpace(protocol))
	return strings.ToLower(strings.TrimSpace(protocol))
}

func appendUniqueProtocol(values []string, protocol string) []string {
	if protocol == "" {
		return values
	}
	for _, existing := range values {
		if strings.EqualFold(existing, protocol) {
			return values
		}
	}
	return append(values, protocol)
}

func containsFoldString(values []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			return true
		}
	}
	return false
}
