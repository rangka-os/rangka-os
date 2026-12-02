package packages

import (
	"fmt"
	"strings"
)

// maxDiffCells bounds the line table unifiedDiff builds; a larger pair of files is shown as one hunk.
const maxDiffCells = 4 << 20

// unifiedDiff is a unified diff (3 lines of context) from a to b, headed --- aName / +++ bName; "" when equal.
func unifiedDiff(aName, bName, a, b string) string {
	if a == b {
		return ""
	}
	al, bl := splitLines(a), splitLines(b)
	type edit struct {
		op   byte // ' ', '-', '+'
		line string
	}
	var edits []edit
	if (len(al)+1)*(len(bl)+1) > maxDiffCells {
		for _, l := range al {
			edits = append(edits, edit{'-', l})
		}
		for _, l := range bl {
			edits = append(edits, edit{'+', l})
		}
	} else {
		// longest common subsequence, then walk it
		n, m := len(al), len(bl)
		lcs := make([][]int32, n+1)
		for i := range lcs {
			lcs[i] = make([]int32, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if al[i] == bl[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else if lcs[i+1][j] >= lcs[i][j+1] {
					lcs[i][j] = lcs[i+1][j]
				} else {
					lcs[i][j] = lcs[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < n || j < m {
			switch {
			case i < n && j < m && al[i] == bl[j]:
				edits = append(edits, edit{' ', al[i]})
				i, j = i+1, j+1
			case j < m && (i == n || lcs[i][j+1] >= lcs[i+1][j]):
				edits = append(edits, edit{'+', bl[j]})
				j++
			default:
				edits = append(edits, edit{'-', al[i]})
				i++
			}
		}
		// show removals before additions within a run of changes
		for k := 0; k < len(edits); {
			if edits[k].op == ' ' {
				k++
				continue
			}
			e := k
			for e < len(edits) && edits[e].op != ' ' {
				e++
			}
			var minus, plus []edit
			for _, x := range edits[k:e] {
				if x.op == '-' {
					minus = append(minus, x)
				} else {
					plus = append(plus, x)
				}
			}
			copy(edits[k:e], append(minus, plus...))
			k = e
		}
	}
	const ctx = 3
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", aName, bName)
	// positions: aPos/bPos are the 1-based line numbers before edits[k]
	aPos, bPos := make([]int, len(edits)+1), make([]int, len(edits)+1)
	aPos[0], bPos[0] = 1, 1
	for k, e := range edits {
		aPos[k+1], bPos[k+1] = aPos[k], bPos[k]
		if e.op != '+' {
			aPos[k+1]++
		}
		if e.op != '-' {
			bPos[k+1]++
		}
	}
	for k := 0; k < len(edits); {
		if edits[k].op == ' ' {
			k++
			continue
		}
		start := max(k-ctx, 0)
		end := k
		for end < len(edits) {
			if edits[end].op != ' ' {
				end++
				continue
			}
			run := end
			for run < len(edits) && edits[run].op == ' ' {
				run++
			}
			if run == len(edits) || run-end > 2*ctx {
				end = min(end+ctx, len(edits))
				break
			}
			end = run
		}
		aLen, bLen := 0, 0
		for _, e := range edits[start:end] {
			if e.op != '+' {
				aLen++
			}
			if e.op != '-' {
				bLen++
			}
		}
		aStart, bStart := aPos[start], bPos[start]
		if aLen == 0 {
			aStart--
		}
		if bLen == 0 {
			bStart--
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", aStart, aLen, bStart, bLen)
		for _, e := range edits[start:end] {
			sb.WriteByte(e.op)
			sb.WriteString(e.line)
			sb.WriteByte('\n')
		}
		k = end
	}
	return sb.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
