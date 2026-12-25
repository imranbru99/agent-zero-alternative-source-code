package app

import "strings"

// line is one line of a comparison. Kind is "+", "-", " " or "…".
type line struct {
	Kind, Text string
	Old, New   int
}

// compare returns the changed lines between two texts with a little context.
func compare(a, b string) []line {
	x, y := split(a), split(b)
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	post := 0
	for post < len(x)-pre && post < len(y)-pre && x[len(x)-1-post] == y[len(y)-1-post] {
		post++
	}
	all := []line{}
	for i := 0; i < pre; i++ {
		all = append(all, line{" ", x[i], i + 1, i + 1})
	}
	mx, my := x[pre:len(x)-post], y[pre:len(y)-post]
	i, j := 0, 0
	if len(mx)*len(my) <= 4_000_000 {
		// longest common subsequence of the middle part
		w := len(my) + 1
		t := make([]int32, (len(mx)+1)*w)
		for i := len(mx) - 1; i >= 0; i-- {
			for j := len(my) - 1; j >= 0; j-- {
				if mx[i] == my[j] {
					t[i*w+j] = t[(i+1)*w+j+1] + 1
				} else {
					t[i*w+j] = max(t[(i+1)*w+j], t[i*w+j+1])
				}
			}
		}
		for i < len(mx) && j < len(my) {
			switch {
			case mx[i] == my[j]:
				all = append(all, line{" ", mx[i], pre + i + 1, pre + j + 1})
				i++
				j++
			case t[(i+1)*w+j] >= t[i*w+j+1]:
				all = append(all, line{"-", mx[i], pre + i + 1, 0})
				i++
			default:
				all = append(all, line{"+", my[j], 0, pre + j + 1})
				j++
			}
		}
	}
	for ; i < len(mx); i++ {
		all = append(all, line{"-", mx[i], pre + i + 1, 0})
	}
	for ; j < len(my); j++ {
		all = append(all, line{"+", my[j], 0, pre + j + 1})
	}
	for i := 0; i < post; i++ {
		all = append(all, line{" ", x[len(x)-post+i], len(x) - post + i + 1, len(y) - post + i + 1})
	}
	// keep three lines around each change
	keep := make([]bool, len(all))
	for i, l := range all {
		if l.Kind != " " {
			for k := max(0, i-3); k <= min(len(all)-1, i+3); k++ {
				keep[k] = true
			}
		}
	}
	out, gap := []line{}, false
	for i, l := range all {
		if keep[i] {
			l.Text = visible(l.Text)
			out, gap = append(out, l), false
		} else if !gap {
			out, gap = append(out, line{Kind: "…"}), true
		}
	}
	if len(out) == 1 && out[0].Kind == "…" {
		return nil
	}
	return out
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
