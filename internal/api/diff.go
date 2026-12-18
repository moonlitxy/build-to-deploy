package api

import (
	"fmt"
	"strings"
)

type diffOp struct {
	kind byte
	text string
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// unifiedDiff 生成用于页面预览的轻量 unified diff，避免为配置/YAML 对比引入额外依赖。
func unifiedDiff(before, after string) string {
	a := splitDiffLines(before)
	b := splitDiffLines(after)
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return ""
	}
	if n*m > 4_000_000 {
		var out strings.Builder
		fmt.Fprintf(&out, "--- 当前\n+++ 备份\n@@ -1,%d +1,%d @@\n", n, m)
		for _, line := range a {
			fmt.Fprintf(&out, "-%s\n", line)
		}
		for _, line := range b {
			fmt.Fprintf(&out, "+%s\n", line)
		}
		return out.String()
	}

	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	ops := make([]diffOp, 0, n+m)
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && a[i] == b[j]:
			ops = append(ops, diffOp{kind: ' ', text: a[i]})
			i++
			j++
		case j < m && (i == n || dp[i][j+1] >= dp[i+1][j]):
			ops = append(ops, diffOp{kind: '+', text: b[j]})
			j++
		default:
			ops = append(ops, diffOp{kind: '-', text: a[i]})
			i++
		}
	}

	var hunks [][2]int
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		start := max(0, i-3)
		end := min(len(ops), i+4)
		if len(hunks) > 0 && start <= hunks[len(hunks)-1][1] {
			if end > hunks[len(hunks)-1][1] {
				hunks[len(hunks)-1][1] = end
			}
		} else {
			hunks = append(hunks, [2]int{start, end})
		}
	}
	if len(hunks) == 0 {
		return ""
	}

	oldAt := make([]int, len(ops)+1)
	newAt := make([]int, len(ops)+1)
	for i, op := range ops {
		oldAt[i+1] = oldAt[i]
		newAt[i+1] = newAt[i]
		if op.kind != '+' {
			oldAt[i+1]++
		}
		if op.kind != '-' {
			newAt[i+1]++
		}
	}

	var out strings.Builder
	out.WriteString("--- 当前\n+++ 备份\n")
	for _, hunk := range hunks {
		start, end := hunk[0], hunk[1]
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n",
			oldAt[start]+1, oldAt[end]-oldAt[start],
			newAt[start]+1, newAt[end]-newAt[start])
		for _, op := range ops[start:end] {
			fmt.Fprintf(&out, "%c%s\n", op.kind, op.text)
		}
	}
	return out.String()
}
