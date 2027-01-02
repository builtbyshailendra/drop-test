// Package report shows what happened, for people and for programs.
package report

import (
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/builtbyshailendra/drop-test/internal/fix"
	"github.com/builtbyshailendra/drop-test/internal/kube"
	"github.com/builtbyshailendra/drop-test/internal/trial"
	"github.com/builtbyshailendra/drop-test/internal/why"
)

// Round is one trial and what was found in it.
type Round struct {
	Timeline *trial.Timeline
	Finding  *why.Finding
	Fixed    bool // the patch was already in place
}

// Good says that nothing was lost and the change went through.
func (r Round) Good() bool { return len(r.Finding.Reasons) == 0 }

// Result is a whole run.
type Result struct {
	Deployment, Service, Namespace, Path string
	Rate, Replicas                       int
	Copy                                 bool
	Rounds                               []Round
	Patch                                kube.Object
	Steps                                []string
	InCode                               []string
}

// First and last trial.
func (r *Result) first() Round { return r.Rounds[0] }
func (r *Result) last() Round  { return r.Rounds[len(r.Rounds)-1] }

// Lost is how many requests the deployment lost as it is.
func (r *Result) Lost() int { return len(r.first().Finding.Lost) }

// Proven says if the patch was tried and nothing was lost any more.
func (r *Result) Proven() bool { return r.last().Fixed && r.last().Good() }

var what = map[string]string{"rollout": "a new version was rolled out", "scale": "it was scaled down and up again", "evict": "one pod was evicted, like in a node drain"}

// Measured says that requests were sent, so the count means something. Pods
// that don't start are a finding of their own.
func Measured(r Round) bool { return r.Timeline.What == "start" || len(r.Timeline.Requests) > 0 }

// Count says how many requests were lost, and how sure that is when it's none.
func Count(r Round) string {
	if r.Timeline.What == "start" {
		return "The pods don't start, so nothing could be sent to them"
	}
	lost, all := len(r.Finding.Lost), len(r.Timeline.Requests)
	if all == 0 {
		return "No request was sent while " + what[r.Timeline.What] + ", so nothing was measured"
	}
	s := fmt.Sprintf("%s of %s requests were lost while %s", thousands(lost), thousands(all), what[r.Timeline.What])
	if lost == 0 && all > 0 {
		// with none in n, the true share is below 3/n with 95% certainty
		s += fmt.Sprintf(". So the true share is very likely below %.2g%%", 300/float64(all))
	}
	return s
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

type paint struct{ on bool }

func (p paint) in(code, s string) string {
	if !p.on || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

const (
	red, green, blue, grey, bold = "31;1", "32", "34", "90", "1"
	width                        = 60
)

// Trial prints one trial: the count, the picture and the reasons.
func Trial(w io.Writer, r Round, color bool) {
	p := paint{color}
	count := Count(r) + "."
	if len(r.Finding.Reasons) == 0 {
		fmt.Fprintf(w, "  %s\n", p.in(green, count))
	} else {
		fmt.Fprintf(w, "  %s\n", p.in(red, count))
	}
	for _, x := range r.Finding.Remarks {
		for i, l := range wrap(x.Headline, 92) {
			fmt.Fprintf(w, "  %s\n", p.in(grey, []string{"", "  "}[min(i, 1)]+l))
		}
	}
	if len(r.Finding.Reasons) == 0 {
		return
	}
	if r.Timeline.What != "start" {
		fmt.Fprintln(w)
		Lanes(w, r, color)
	}
	if len(r.Finding.Reasons) > 0 {
		fmt.Fprintf(w, "\n  %s\n", p.in(bold, "Why"))
		for _, x := range r.Finding.Reasons {
			fmt.Fprintf(w, "  %6s  %s\n", thousands(x.Lost), x.Headline)
			for _, e := range x.Evidence {
				for _, l := range wrap(e, 84) {
					fmt.Fprintf(w, "          %s\n", p.in(grey, l))
				}
			}
		}
	}
}

// Window is the part of a trial that's worth drawing.
func Window(t *trial.Timeline) (from, to float64) {
	return max(0, t.Changed-1), min(t.Length, t.Quiet+1)
}

// Lanes draws two bars for every pod: when it was sent traffic and when it answered.
func Lanes(w io.Writer, r Round, color bool) {
	p := paint{color}
	t := r.Timeline
	from, to := Window(t)
	col := func(at float64) int { return int(math.Round((at - from) / (to - from) * width)) }
	bar := func(spans []trial.Span, mark string) string {
		line := make([]bool, width)
		for _, s := range spans {
			for i := max(0, col(s.From)); i < min(width, col(min(s.To, to))); i++ {
				line[i] = true
			}
		}
		var b strings.Builder
		for _, on := range line {
			if on {
				b.WriteString(mark)
			} else {
				b.WriteString(" ")
			}
		}
		return strings.TrimRight(b.String(), " ")
	}
	olds, news, hidden := 0, 0, 0
	for _, pod := range t.Pods {
		name := ""
		if pod.Old {
			olds++
			name = fmt.Sprintf("old %d", olds)
		} else {
			news++
			name = fmt.Sprintf("new %d", news)
		}
		lost := make([]int, width+1)
		n := 0
		for _, l := range r.Finding.Lost {
			if l.Pod == pod.Name {
				lost[min(width, max(0, col(l.At)))]++
				n++
			}
		}
		if len(t.Pods) > 8 && n == 0 {
			hidden++
			continue
		}
		sent := bar(pod.Sent, "━")
		if late := r.Finding.Late[pod.Name]; late > trial.Last(pod.Sent) { // it still came, although the list of endpoints says no
			sent += strings.Repeat("╍", max(1, min(width, col(late))-len([]rune(sent))))
		}
		fmt.Fprintf(w, "  %-6s gets traffic %s\n", name, p.in(blue, sent))
		fmt.Fprintf(w, "  %-6s answers      %s\n", "", p.in(green, bar(pod.Works, "━")))
		if n > 0 {
			var b strings.Builder
			for _, k := range lost {
				if k > 0 {
					b.WriteString("×")
				} else {
					b.WriteString(" ")
				}
			}
			fmt.Fprintf(w, "  %-6s lost         %s %s\n", "", p.in(red, strings.TrimRight(b.String(), " ")), p.in(red, fmt.Sprint(n)))
		}
	}
	if hidden > 0 {
		fmt.Fprintf(w, "  %s\n", p.in(grey, fmt.Sprintf("and %d more pods that lost nothing", hidden)))
	}
	left, right := fmt.Sprintf("%.0f s", from-t.Changed), fmt.Sprintf("%.0f s after the change", to-t.Changed)
	fmt.Fprintf(w, "  %-19s %s%s%s\n", "", p.in(grey, left), strings.Repeat(" ", max(1, width-len(left)-len(right))), p.in(grey, right))
}

// Fix prints the patch and what it does.
func Fix(w io.Writer, r *Result, color bool) {
	p := paint{color}
	if len(r.Steps) > 0 {
		fmt.Fprintf(w, "\n  %s\n", p.in(bold, "The fix"))
		for _, s := range r.Steps {
			for i, l := range wrap(s, 88) {
				fmt.Fprintf(w, "  %s %s\n", []string{"-", " "}[min(i, 1)], l)
			}
		}
		fmt.Fprintln(w)
		for _, l := range strings.Split(strings.TrimRight(fix.YAML(r.Patch), "\n"), "\n") {
			fmt.Fprintf(w, "      %s\n", p.in(blue, l))
		}
	}
	if len(r.InCode) > 0 {
		fmt.Fprintf(w, "\n  %s\n", p.in(bold, "This needs a change in the program"))
		for _, s := range r.InCode {
			for i, l := range wrap(s, 88) {
				fmt.Fprintf(w, "  %s %s\n", []string{"-", " "}[min(i, 1)], l)
			}
		}
	}
}

func wrap(s string, n int) []string {
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		if len(line)+len(word)+1 > n && line != "" {
			out = append(out, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	return append(out, line)
}
