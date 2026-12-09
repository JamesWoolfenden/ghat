package core

import (
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	// exprRe finds each ${{ ... }} expression inside a string.
	exprRe = regexp.MustCompile(`\$\{\{\s*(.*?)\s*\}\}`)
	// untrustedExprRe matches attacker-controllable contexts: anything under
	// github.event.* (issue/PR titles, comment bodies, branch names...) and
	// github.head_ref. The leading class stops "foo.github.event" and similar
	// from matching while still catching toJSON(github.event.x).
	untrustedExprRe = regexp.MustCompile(`(?:^|[^\w.])(?:github\.event\.|github\.head_ref\b)`)
	// inputsExprRe matches workflow inputs. Only treated as untrusted on
	// triggers where a caller or commenter can supply arbitrary strings.
	inputsExprRe = regexp.MustCompile(`(?:^|[^\w.])inputs\.`)
	// inputTriggerRe detects triggers where inputs.* is caller-controlled.
	inputTriggerRe = regexp.MustCompile(`(?m)^\s*(?:workflow_dispatch|workflow_call|issue_comment)\s*:|\[[^\]\n]*(?:workflow_dispatch|workflow_call|issue_comment)[^\]\n]*\]|^\s*-\s*(?:workflow_dispatch|workflow_call|issue_comment)\s*$`)
)

// findRunInjection reports the first run: script that interpolates an
// attacker-controlled ${{ }} expression directly into the shell. It parses the
// YAML so multi-line (run: | and run: >-) blocks are covered; expressions
// passed through env: and read as $VAR are not flagged because they never
// appear in the run string. line is 1-based, expr is the offending expression.
//
// If the content is not valid YAML it falls back to the line regex, so a
// malformed workflow still gets the old behaviour rather than a pass.
func findRunInjection(content []byte) (line int, expr string, found bool) {
	var root yaml.Node
	if err := yaml.Unmarshal(content, &root); err != nil || len(root.Content) == 0 {
		if loc := runInjectRe.FindIndex(content); loc != nil {
			return offsetToLine(content, loc[0]), "github.event.*", true
		}
		return 0, "", false
	}

	inputsUntrusted := inputTriggerRe.Match(content)
	lines := strings.Split(string(content), "\n")

	var walk func(n *yaml.Node) bool
	walk = func(n *yaml.Node) bool {
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				if k.Value == "run" && v.Kind == yaml.ScalarNode {
					if e, ok := untrustedExpr(v.Value, inputsUntrusted); ok {
						line, expr, found = exprLine(lines, v, e), e, true
						return true
					}
					continue
				}
				if walk(v) {
					return true
				}
			}
		case yaml.SequenceNode, yaml.DocumentNode:
			for _, c := range n.Content {
				if walk(c) {
					return true
				}
			}
		}
		return false
	}
	walk(&root)
	return line, expr, found
}

// untrustedExpr returns the first attacker-controlled expression in script.
func untrustedExpr(script string, inputsUntrusted bool) (string, bool) {
	for _, m := range exprRe.FindAllStringSubmatch(script, -1) {
		e := m[1]
		if untrustedExprRe.MatchString(e) || (inputsUntrusted && inputsExprRe.MatchString(e)) {
			return e, true
		}
	}
	return "", false
}

// exprLine locates the source line of expr. A plain scalar sits on the node's
// own line; for block scalars the expression is on a later line, and folded
// (>) blocks don't preserve line numbers, so search forward for it.
func exprLine(lines []string, v *yaml.Node, expr string) int {
	if v.Style&(yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
		return v.Line
	}
	for i := v.Line; i < len(lines); i++ {
		if strings.Contains(lines[i], expr) {
			return i + 1
		}
	}
	return v.Line
}
