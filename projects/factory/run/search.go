package run

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

const defaultMaxSearchResults = 10

var stopWords = map[string]bool{
	"a": true, "an": true, "the": true, "to": true, "for": true, "of": true,
	"in": true, "on": true, "at": true, "by": true, "and": true, "or": true,
	"with": true, "from": true, "is": true, "it": true, "be": true, "as": true,
	"i": true, "me": true, "my": true, "we": true, "use": true, "using": true,
	"tool": true, "tools": true, "get": true, "find": true, "need": true,
}

// MatchedTool is one caller-allowed tool selected by find_tools.
type MatchedTool struct {
	Endpoint    string         `json:"endpoint"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Descriptor  ToolDescriptor `json:"-"`
}

// SearchResult is returned by find_tools.
type SearchResult struct {
	Stubs   string        `json:"stubs"`
	Matches []MatchedTool `json:"matches"`
	Helpers []string      `json:"helpers,omitempty"`
}

type scoredTool struct {
	endpoint    Endpoint
	endpointIdx int
	desc        ToolDescriptor
	score       int
}

// SearchTools ranks a caller's discovered allowlisted tools against intent and
// renders concise typed TypeScript stubs for use in run(script).
func SearchTools(policy *CallerPolicy, discovered map[string][]ToolDescriptor, intent string, maxResults int) SearchResult {
	if maxResults <= 0 {
		maxResults = defaultMaxSearchResults
	}
	tokens := tokenize(intent)

	var candidates []scoredTool
	for epIdx, ep := range policy.Endpoints {
		for _, desc := range discovered[ep.Name] {
			if !ep.AllowsTool(desc.Name) {
				continue
			}
			score := scoreTool(tokens, ep, desc)
			candidates = append(candidates, scoredTool{
				endpoint:    ep,
				endpointIdx: epIdx,
				desc:        desc,
				score:       score,
			})
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].endpointIdx != candidates[j].endpointIdx {
			return candidates[i].endpointIdx < candidates[j].endpointIdx
		}
		return candidates[i].desc.Name < candidates[j].desc.Name
	})

	var selected []scoredTool
	if len(tokens) > 0 {
		for _, c := range candidates {
			if c.score > 0 {
				selected = append(selected, c)
				if len(selected) >= maxResults {
					break
				}
			}
		}
	}
	if len(selected) == 0 {
		limit := min(len(candidates), maxResults)
		selected = candidates[:limit]
	}

	matches := make([]MatchedTool, 0, len(selected))
	for _, s := range selected {
		matches = append(matches, MatchedTool{
			Endpoint:    s.endpoint.Name,
			Name:        s.desc.Name,
			Description: s.desc.Description,
			Descriptor:  s.desc,
		})
	}

	var helpers []string
	if policy.WorkersAI {
		helpers = []string{"extract", "decide"}
	}

	return SearchResult{
		Stubs:   formatStubs(policy, matches),
		Matches: matches,
		Helpers: helpers,
	}
}

func tokenize(s string) []string {
	var raw []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			raw = append(raw, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	var prev rune
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if cur.Len() > 0 && unicode.IsUpper(r) && unicode.IsLower(prev) {
				flush()
			}
			cur.WriteRune(r)
		default:
			flush()
		}
		prev = r
	}
	flush()

	seen := map[string]bool{}
	var out []string
	for _, tok := range raw {
		if len(tok) < 2 || stopWords[tok] || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

func scoreTool(tokens []string, ep Endpoint, desc ToolDescriptor) int {
	if len(tokens) == 0 {
		return 0
	}
	nameLower := strings.ToLower(desc.Name)
	nameToks := toSet(tokenize(desc.Name))
	epNameToks := toSet(tokenize(ep.Name))
	descToks := toSet(tokenize(desc.Description))
	epDescToks := toSet(tokenize(ep.Description))
	propToks := schemaPropTokens(desc.InputSchema)

	score := 0
	for _, tok := range tokens {
		if nameLower == tok {
			score += 50
			continue
		}
		if nameToks[tok] {
			score += 15
		} else if strings.Contains(nameLower, tok) {
			score += 8
		}
		if epNameToks[tok] {
			score += 10
		}
		if descToks[tok] {
			score += 5
		}
		if propToks[tok] {
			score += 4
		}
		if epDescToks[tok] {
			score += 3
		}
	}
	return score
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

func schemaPropTokens(raw RawJSON) map[string]bool {
	if len(raw) == 0 {
		return nil
	}
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil
	}
	out := map[string]bool{}
	for name, prop := range schema.Properties {
		for _, t := range tokenize(name) {
			out[t] = true
		}
		for _, t := range tokenize(prop.Description) {
			out[t] = true
		}
	}
	return out
}

func formatStubs(policy *CallerPolicy, matches []MatchedTool) string {
	var b strings.Builder
	b.WriteString("// Call tools inside run(script) via `await codemode.<toolName>(args)`.\n")
	b.WriteString("// Use `print(...)` to return the final summary (max 64 KiB, 100 calls, 55s).\n")
	if len(matches) > 0 {
		b.WriteString("declare const codemode: {\n")
		for _, m := range matches {
			if m.Description != "" {
				b.WriteString("  /** ")
				b.WriteString(compactComment(m.Description, 220))
				b.WriteString(" */\n")
			}
			b.WriteString("  ")
			b.WriteString(formatMethodName(m.Name))
			b.WriteString("(args: ")
			b.WriteString(schemaToTS(m.Descriptor.InputSchema))
			b.WriteString("): Promise<unknown>;\n")
		}
		b.WriteString("};\n")
	} else {
		b.WriteString("// No MCP tools matched for this caller.\n")
	}

	if policy.WorkersAI {
		b.WriteString("\n// Built-in Workers AI helpers available directly in run(script):\n")
		b.WriteString("/** Extract structured fields from long text using Clairic (accepts field names or typed Clairic field schemas). */\n")
		b.WriteString("declare function extract(text: unknown, fields: string[] | Record<string, { type: string; instructions?: string; [k: string]: unknown }>): Promise<Record<string, unknown>>;\n")
		b.WriteString("/** Answer questions about state using Clef-flash (accepts yes/no question strings or typed Clef question schemas). */\n")
		b.WriteString("declare function decide(state: unknown, questions: string[] | Record<string, { type: string; instructions?: string; criteria?: unknown }>): Promise<Record<string, unknown>>;\n")
	}

	if policy.HasEndpoint("playwright") {
		b.WriteString("\n")
		b.WriteString(playwrightWorkedExample)
	}
	return b.String()
}

const playwrightWorkedExample = `// Worked example: web research driving playwright browser tabs + extract + decide
// (return only the collated summary via print):
/*
function checked(result, operation, source) {
  if (result?.isError) throw Error(operation + " failed for " + source);
  return result;
}
const query = "Playwright browser contexts";
const searchURL = "https://www.google.com/search?q=" + encodeURIComponent(query);
try {
  checked(await codemode.browser_navigate({ url: searchURL }), "Navigate", searchURL);
  const search = checked(await codemode.browser_snapshot({}), "Search snapshot", searchURL);
  const candidates = await extract(search, {
    links: { type: "text", instructions: "List up to five relevant result titles and their full public HTTPS URLs, one per line." }
  });
  const links = (candidates.fields.links.value || "").split("\n").slice(0, 5);
  const urls = new Set();
  for (const link of links) {
    const url = link.match(/https:\/\/[^\s]+/)?.[0];
    if (!url || !JSON.stringify(search).includes(url)) continue;
    const pick = await decide({ query, link }, ["Does this result address the query?"]);
    if (!(pick.answers["Does this result address the query?"]?.noul >= 0.5)) continue;
    urls.add(url);
  }
  const tabs = [...urls].map((url, i) => ({ url, isolatedContext: "research-" + i }));
  await Promise.all(tabs.map(async tab => checked(await codemode.browser_tabs({ action: "new", ...tab }), "Open tab", tab.url)));
  const inventory = checked(await codemode.browser_snapshot({}), "Tab inventory", searchURL);
  const headers = inventory.content.flatMap(item => (item.text || "").split("\n"));
  const pages = [];
  for (const tab of tabs) {
    const suffix = " [isolatedContext: " + tab.isolatedContext + "]";
    const header = headers.find(line => line.startsWith("- ") && line.endsWith(suffix));
    const match = header?.slice(0, -suffix.length).match(/^- (\d+):.*\]\((https?:\/\/.+)\)$/);
    if (!match) throw Error("Cannot identify the result tab");
    const url = match[2];
    checked(await codemode.browser_tabs({ action: "select", index: Number(match[1]) }), "Select tab", url);
    const snapshot = checked(await codemode.browser_snapshot({}), "Snapshot", url);
    pages.push({ url, snapshot });
  }
  const summaries = await Promise.all(pages.map(async ({ url, snapshot }) => ({
    url, facts: (await extract(snapshot, ["key_facts"])).fields.key_facts.value
  })));
  print(JSON.stringify(summaries));
} finally {
  await codemode.browser_close({});
}
*/
`

func compactComment(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, "*/", "* /")
	if len(s) > maxLen {
		return truncateUTF8(s, maxLen-3) + "..."
	}
	return s
}

func formatMethodName(name string) string {
	if isTSIdent(name) {
		return name
	}
	b, _ := json.Marshal(name)
	return string(b)
}

func isTSIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !unicode.IsLetter(r) && r != '_' && r != '$' {
				return false
			}
		} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' {
			return false
		}
	}
	return true
}

func schemaToTS(raw RawJSON) string {
	if len(raw) == 0 {
		return "Record<string, unknown>"
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return "Record<string, unknown>"
	}
	return renderTSType(m, 0)
}

func renderTSType(schema map[string]any, depth int) string {
	if depth > 4 || len(schema) == 0 {
		return "unknown"
	}
	if enumVals, ok := schema["enum"].([]any); ok && len(enumVals) > 0 {
		parts := make([]string, 0, len(enumVals))
		for _, v := range enumVals {
			b, err := json.Marshal(v)
			if err == nil {
				parts = append(parts, string(b))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " | ")
		}
	}
	typ, _ := schema["type"].(string)
	switch typ {
	case "string":
		return "string"
	case "integer", "number":
		return "number"
	case "boolean":
		return "boolean"
	case "array":
		if items, ok := schema["items"].(map[string]any); ok {
			return fmt.Sprintf("Array<%s>", renderTSType(items, depth+1))
		}
		return "unknown[]"
	case "object", "":
		props, _ := schema["properties"].(map[string]any)
		if len(props) == 0 {
			if ap, ok := schema["additionalProperties"].(map[string]any); ok {
				return fmt.Sprintf("Record<string, %s>", renderTSType(ap, depth+1))
			}
			return "Record<string, unknown>"
		}
		reqSet := map[string]bool{}
		if reqList, ok := schema["required"].([]any); ok {
			for _, r := range reqList {
				if rs, ok := r.(string); ok {
					reqSet[rs] = true
				}
			}
		}
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fields := make([]string, 0, len(keys))
		for _, k := range keys {
			sub, _ := props[k].(map[string]any)
			opt := "?"
			if reqSet[k] {
				opt = ""
			}
			fields = append(fields, fmt.Sprintf("%s%s: %s", formatMethodName(k), opt, renderTSType(sub, depth+1)))
		}
		return "{ " + strings.Join(fields, "; ") + " }"
	default:
		return "unknown"
	}
}
