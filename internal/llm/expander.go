package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ExpandSystem is the system prompt of idea expansion.
const ExpandSystem = `You are a research librarian for physics, mathematics and AI. You translate a free-text research idea into the technical vocabulary that open problems, conjectures and papers use.`

// ExpandPrompt builds the user prompt for an idea. The worked example is deliberately not
// part of the evaluation set (docs/llm.md).
func ExpandPrompt(idea string, n int) string {
	return fmt.Sprintf(`Research idea: %q

List up to %d short search queries (2 to 8 words each). Each query names one established concept, sub-problem,
known obstacle or open question that the idea depends on, in the words a physicist, mathematician or
machine-learning researcher would put in the title of an open problem: the underlying theory, the equations,
conditions, conjectures, theorems or quantities involved, and the main known obstacles. No explanations,
no repetition of the idea itself.

Example for the idea "perpetual motion machine powered by vacuum energy":
{"queries": ["extracting energy from the Casimir effect", "zero-point energy of the quantum vacuum", "second law of thermodynamics violations", "quantum energy teleportation", "stability of the vacuum state"]}

Answer as JSON: {"queries": ["first query", "second query", ...]} with at least 3 queries.`, idea, n)
}

var queriesSchema = []byte(`{"type":"object","properties":{"queries":{"type":"array","items":{"type":"string"},"minItems":2,"maxItems":8}},"required":["queries"]}`)

// Expander implements idea.Expander with an LLM backend.
type Expander struct {
	B Backend
	N int // max sub-queries (default 6)
}

// Name implements idea.Expander.
func (e *Expander) Name() string { return e.B.Name() }

// Expand implements idea.Expander.
func (e *Expander) Expand(ctx context.Context, idea string) ([]string, error) {
	n := e.N
	if n <= 0 {
		n = 6
	}
	var raw json.RawMessage
	req := Request{System: ExpandSystem, Prompt: ExpandPrompt(idea, n), MaxTokens: 400, Schema: queriesSchema}
	if err := CompleteJSON(ctx, e.B, req, &raw); err != nil {
		return nil, err
	}
	qs, err := parseQueries(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", e.B.Name(), err)
	}
	out := make([]string, 0, n)
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(idea)): true}
	for _, q := range qs {
		q = strings.Trim(strings.TrimSpace(q), `"'.;`)
		if q == "" || len(q) > 200 || seen[strings.ToLower(q)] {
			continue
		}
		seen[strings.ToLower(q)] = true
		out = append(out, q)
		if len(out) == n {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no sub-queries in the answer", e.B.Name())
	}
	return out, nil
}

// parseQueries accepts {"queries": [...]}, any object with one string array, or a bare array.
func parseQueries(raw json.RawMessage) ([]string, error) {
	var arr []any
	if json.Unmarshal(raw, &arr) == nil {
		return stringsOf(arr), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if v, ok := obj["queries"].([]any); ok {
		return stringsOf(v), nil
	}
	for _, v := range obj {
		if a, ok := v.([]any); ok {
			return stringsOf(a), nil
		}
	}
	return nil, fmt.Errorf("no query list in %s", truncate(string(raw), 100))
}

func stringsOf(a []any) []string {
	var out []string
	for _, x := range a {
		switch v := x.(type) {
		case string:
			out = append(out, v)
		case map[string]any: // {"query": "..."} items
			for _, k := range []string{"query", "q", "text", "concept"} {
				if s, ok := v[k].(string); ok {
					out = append(out, s)
					break
				}
			}
		}
	}
	return out
}

// TextLLM adapts a Backend to the catalog.LLM interface (prompt in, text out).
type TextLLM struct {
	B    Backend
	JSON bool
}

// Complete implements catalog.LLM.
func (t TextLLM) Complete(ctx context.Context, prompt string) (string, error) {
	return t.B.Complete(ctx, Request{Prompt: prompt, JSON: t.JSON})
}
