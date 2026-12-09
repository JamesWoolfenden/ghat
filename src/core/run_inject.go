package core

import (
	"regexp"
	"strings"
)

var (
	// runKeyRe matches a "run:" key, optionally behind a list-item dash, and
	// captures whatever follows the colon.
	runKeyRe = regexp.MustCompile(`^(\s*(?:-\s+)?)run:(.*)$`)
	// eventExprRe matches a ${{ github.event.* }} expression.
	eventExprRe = regexp.MustCompile(`\$\{\{\s*github\.event\.`)
	// blockScalarRe matches a YAML block scalar header: |, >, with optional
	// chomping/indent indicators and a trailing comment.
	blockScalarRe = regexp.MustCompile(`^\s*[|>][+-]?[0-9]?[+-]?\s*(?:#.*)?$`)
)

// findRunInjection returns the byte offset of the first line in a workflow
// where a github.event.* expression is interpolated into a run: script, or -1.
// It covers inline scripts ("run: echo ${{ ... }}") and the lines of a block
// scalar ("run: |" followed by indented lines), where the injection is not on
// the run: line itself.
func findRunInjection(content []byte) int {
	lines := strings.SplitAfter(string(content), "\n")
	offset := 0
	blockCol := -1 // key column of an open run: block scalar; -1 when none
	for _, line := range lines {
		start := offset
		offset += len(line)
		text := strings.TrimRight(line, "\r\n")

		if blockCol >= 0 {
			if strings.TrimSpace(text) == "" {
				continue
			}
			if leadingSpaces(text) > blockCol {
				if eventExprRe.MatchString(text) {
					return start
				}
				continue
			}
			blockCol = -1 // dedent: the block scalar has ended
		}

		m := runKeyRe.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		rest := m[2]
		if blockScalarRe.MatchString(rest) {
			blockCol = len(m[1])
			continue
		}
		if eventExprRe.MatchString(rest) {
			return start
		}
	}
	return -1
}

func leadingSpaces(s string) int {
	return len(s) - len(strings.TrimLeft(s, " \t"))
}
