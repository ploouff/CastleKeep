//go:build !js

package main

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// TestChartIndicators runs the page's own indicator functions (web/index.html,
// between "indicators:start" and "indicators:end") in Node with known answers.
func TestChartIndicators(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node isn't installed")
	}
	page, _ := webFS.ReadFile("web/index.html")
	_, code, ok := strings.Cut(string(page), "// indicators:start")
	code, _, ok2 := strings.Cut(code, "// indicators:end")
	if !ok || !ok2 {
		t.Fatal("the page has no indicator functions")
	}
	_, code, _ = strings.Cut(code, "\n")
	cmd := exec.Command(node, "-e", code+`
const near = (got, want, by) => got.length === want.length && got.every((v, i) => want[i] === null ? v === null : v !== null && Math.abs(v - want[i]) <= by);
// The usual worked example of a 14-day RSI.
const p = [44.3389, 44.0902, 44.1497, 43.6124, 44.3278, 44.8264, 45.0955, 45.4245, 45.8433, 46.0826, 45.8931, 46.0328, 45.6140, 46.2820, 46.2820, 46.0028, 46.0328, 46.4116, 46.2222, 45.6439];
const b = bands([2, 4, 4, 4, 5, 5, 7, 9, 5], 8, 2); // mean 5, standard deviation 2
console.log(JSON.stringify({
  average: near(sma([1, 2, 3, 4, 5], 3), [null, null, 2, 3, 4], 1e-9),
  averageTooShort: near(sma([1, 2], 3), [null, null], 0),
  bands: b.length === 9 && b[6] === null && near(b[7], [1, 9], 1e-9),
  bandsFlat: near(bands([7, 7, 7], 3, 2)[2], [7, 7], 1e-9),
  rsi: near(rsi(p, 14), [...Array(14).fill(null), 70.53, 66.32, 66.55, 69.41, 66.36, 57.97], 0.01),
  rsiFlat: rsi(Array(20).fill(5), 14)[19] === 50,
  rsiUp: rsi([...Array(20).keys()], 14)[19] === 100,
  rsiDown: rsi([...Array(20).keys()].reverse(), 14)[19] === 0,
  // Prices in the page's own unit (millionths of a dollar), as big as they get.
  bigNumbers: near(sma(Array(1500).fill(95e9).map((v, i) => v + i % 7 * 1e6), 7).slice(-1), [95e9 + 3e6], 1),
}));`)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var got map[string]bool
	if err := json.Unmarshal(out, &got); err != nil || len(got) != 9 {
		t.Fatalf("%v: %s", err, out)
	}
	for name, ok := range got {
		if !ok {
			t.Errorf("%s is wrong", name)
		}
	}
}
