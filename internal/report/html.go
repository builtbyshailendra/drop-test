package report

import (
	_ "embed"
	"fmt"
	"html/template"
	"os"
	"strings"

	"github.com/builtbyshailendra/drop-test/internal/fix"
	"github.com/builtbyshailendra/drop-test/internal/trial"
	"github.com/builtbyshailendra/drop-test/internal/why"
)

//go:embed page.html
var page string

type htmlRound struct {
	Fixed, Good bool
	Count       string
	Remarks     []why.Reason
	Reasons     []why.Reason
	Picture     template.HTML
}

func (r *Result) html(path string) error {
	t, err := template.New("page").Parse(page)
	if err != nil {
		return err
	}
	rounds := []htmlRound{}
	for _, x := range r.Rounds {
		rounds = append(rounds, htmlRound{x.Fixed, x.Good(), Count(x), x.Finding.Remarks, x.Finding.Reasons, template.HTML(Picture(x))})
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return t.Execute(f, map[string]any{"R": r, "Rounds": rounds, "Patch": fix.YAML(r.Patch)})
}

// Picture draws a round as SVG: two bars for each pod, and a mark for each lost request.
// Where a pod gets traffic and doesn't answer, there's a hole between the bars, and it's coloured.
func Picture(x Round) string {
	if x.Timeline.What == "start" {
		return ""
	}
	const left, right, top, row = 70.0, 990.0, 26.0, 46.0
	t := x.Timeline
	from, to := Window(t)
	px := func(at float64) float64 { return left + (min(max(at, from), to)-from)/(to-from)*(right-left) }
	var b strings.Builder
	height := top + row*float64(len(t.Pods)) + 26
	fmt.Fprintf(&b, `<svg viewBox="0 0 1000 %.0f" role="img" aria-label="When each pod got traffic and when it answered">`, height)
	fmt.Fprintf(&b, `<path d="M%.1f %.0fV%.0f" stroke="var(--soft)" stroke-dasharray="3 3"/><text class="s" x="%.1f" y="12">the change</text>`, px(t.Changed), top-8, height-22, px(t.Changed)+5)
	olds, news := 0, 0
	for i, p := range t.Pods {
		y := top + row*float64(i)
		name := ""
		if p.Old {
			olds++
			name = fmt.Sprintf("old %d", olds)
		} else {
			news++
			name = fmt.Sprintf("new %d", news)
		}
		fmt.Fprintf(&b, `<text x="0" y="%.1f">%s</text>`, y+17, name)
		late := x.Finding.Late[p.Name]
		for _, h := range holes(p, late, from, to) {
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="30" fill="var(--hole)"/>`, px(h.From), y, max(1, px(h.To)-px(h.From)))
		}
		bar := func(spans []trial.Span, y float64, color string) {
			for _, s := range spans {
				if s.To > from && s.From < to {
					fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="8" fill="var(--%s)"/>`, px(s.From), y, max(1, px(s.To)-px(s.From)), color)
				}
			}
		}
		bar(p.Sent, y+3, "sent")
		if end := trial.Last(p.Sent); late > end {
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="8" fill="var(--sent)" opacity=".45"/>`, px(end), y+3, max(2, px(late)-px(end)))
		}
		bar(p.Works, y+14, "works")
		n := 0
		for _, l := range x.Finding.Lost {
			if l.Pod == p.Name {
				n++
				fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="1.6" height="8" fill="var(--lost)"/>`, px(l.At), y+24)
			}
		}
		if n > 0 {
			fmt.Fprintf(&b, `<text x="0" y="%.1f" style="fill:var(--lost)">%d lost</text>`, y+31, n)
		}
	}
	step := 1.0
	for (to-from)/step > 12 {
		step *= 2
		if step == 4 {
			step = 5
		}
	}
	for s := 0.0; t.Changed+s <= to; s += step {
		fmt.Fprintf(&b, `<text class="s" x="%.1f" y="%.0f" text-anchor="middle">%.0f s</text>`, px(t.Changed+s), height-6, s)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// holes are the times in which a pod got traffic and gave no good answer.
func holes(p *trial.Pod, late, from, to float64) []trial.Span {
	var out []trial.Span
	const step = 0.01
	open := false
	for at := from; at < to; at += step {
		hole := (p.SentAt(at) || p.Told < at && at <= late) && !p.WorksAt(at)
		if hole && !open {
			out = append(out, trial.Span{From: at, To: at})
		}
		if hole {
			out[len(out)-1].To = at + step
		}
		open = hole
	}
	kept := out[:0]
	for _, s := range out {
		if s.To-s.From > 0.05 { // less than that is only the way of measuring
			kept = append(kept, s)
		}
	}
	return kept
}

// markdown is a summary for the page that GitHub shows for a run.
func (r *Result) markdown() string {
	var b strings.Builder
	first := r.first()
	mark := "✅"
	if !first.Good() {
		mark = "❌"
	}
	fmt.Fprintf(&b, "### %s Drop Test: %s\n\n%s.\n\n", mark, r.Deployment, Count(first))
	if len(first.Finding.Reasons) > 0 {
		b.WriteString("| Lost | Why |\n|---:|---|\n")
		for _, x := range first.Finding.Reasons {
			fmt.Fprintf(&b, "| %d | %s %s |\n", x.Lost, x.Headline, strings.Join(x.Evidence, " "))
		}
		var lanes strings.Builder
		Lanes(&lanes, first, false)
		fmt.Fprintf(&b, "\n<details><summary>The picture</summary>\n\n```\n%s```\n</details>\n", lanes.String())
	}
	for _, x := range first.Finding.Remarks {
		fmt.Fprintf(&b, "\n%s\n", x.Headline)
	}
	if len(r.Patch) > 0 {
		b.WriteString("\n**The fix**")
		if r.Proven() {
			fmt.Fprintf(&b, ", tried on a copy: %s.", Count(r.last()))
		}
		fmt.Fprintf(&b, "\n\n```yaml\n%s```\n", fix.YAML(r.Patch))
	}
	for _, x := range r.InCode {
		fmt.Fprintf(&b, "\n- %s\n", x)
	}
	return b.String()
}
