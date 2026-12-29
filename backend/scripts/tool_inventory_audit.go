//go:build ignore

// Run from backend with go run ./scripts/tool_inventory_audit.go [-csv].
// The document supplies the task labels. All tool identities come from the registry.
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
)

func main() {
	asCSV := flag.Bool("csv", false, "write one CSV record per canonical name")
	doc := flag.String("doc", "../docs/tools/builtin-tool-inventory.md", "inventory document")
	flag.Parse()
	raw, err := os.ReadFile(*doc)
	if err != nil {
		fail("%v", err)
	}
	tasks, categories := readTasks(string(raw))
	entries := toolregistry.Entries()
	aliases, families := 0, 0
	var missing, unclassified []string
	// Entries are sorted by name. Keep names in that order within each task.
	sort.SliceStable(entries, func(i, j int) bool {
		return tasks[entries[i].Name] < tasks[entries[j].Name]
	})
	records := [][]string{{"task", "name", "aliases", "registry_group", "policy_kind", "exposure", "write_like", "shell_like", "delegation"}}
	for _, entry := range entries {
		task, ok := tasks[entry.Name]
		if !ok {
			missing = append(missing, entry.Name)
		}
		if len(entry.Aliases) > 0 {
			families++
			aliases += len(entry.Aliases)
		}
		tax, ok := policy.LookupToolTaxonomy(entry.Name)
		if !ok {
			unclassified = append(unclassified, entry.Name)
		}
		var exposure []string
		for _, path := range entry.Exposure {
			exposure = append(exposure, string(path))
		}
		records = append(records, []string{task, entry.Name, strings.Join(entry.Aliases, " "),
			string(entry.Group), tax.Kind, strings.Join(exposure, " "),
			strconv.FormatBool(entry.WriteLike), strconv.FormatBool(entry.ShellLike), strconv.FormatBool(entry.Delegation)})
	}
	if len(missing) != 0 {
		fail("missing from document: %s", strings.Join(missing, ", "))
	}
	if *asCSV {
		if err := csv.NewWriter(os.Stdout).WriteAll(records); err != nil {
			fail("%v", err)
		}
		return
	}
	fmt.Printf("%d task categories, %d canonical names, %d explicit aliases across %d families\n",
		categories, len(entries), aliases, families)
	for _, group := range toolregistry.Groups() {
		fmt.Printf("%-16s %2d\n", group.ID, len(toolregistry.ByGroup(group.ID)))
	}
	fmt.Printf("policy table: %d names, registry names without a policy row: %v\n", len(policy.KnownToolTaxonomyNames()), unclassified)
}

// Each data row is | task | count | canonical names in backticks | guidance |.
func readTasks(markdown string) (map[string]string, int) {
	_, after, ok := strings.Cut(markdown, "<!-- inventory:start -->")
	table, _, end := strings.Cut(after, "<!-- inventory:end -->")
	if !ok || !end {
		fail("inventory table markers missing")
	}
	tasks := make(map[string]string)
	categories := make(map[string]bool)
	rows := strings.Split(strings.TrimSpace(table), "\n")
	if len(rows) < 3 {
		fail("inventory table is empty")
	}
	for _, line := range rows[2:] { // Skip the header and Markdown alignment row.
		cells := strings.SplitN(strings.TrimSpace(line), "|", 5)
		if len(cells) != 5 {
			fail("invalid inventory row: %s", line)
		}
		task := strings.TrimSpace(cells[1])
		count, err := strconv.Atoi(strings.TrimSpace(cells[2]))
		names := strings.Split(cells[3], "、")
		if task == "" || categories[task] || err != nil || count != len(names) {
			fail("invalid category or count: %s", line)
		}
		categories[task] = true
		for _, rawName := range names {
			name := strings.Trim(strings.TrimSpace(rawName), "`")
			if entry, ok := toolregistry.Lookup(name); !ok || entry.Name != name {
				fail("%s: %q is not a registered canonical name", task, name)
			}
			if previous, duplicate := tasks[name]; duplicate {
				fail("%s occurs in both %s and %s", name, previous, task)
			}
			tasks[name] = task
		}
	}
	return tasks, len(categories)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
