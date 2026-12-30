package report

import (
	"encoding/json"
	"math"
	"os"

	"github.com/builtbyshailendra/drop-test/internal/trial"
)

// Write writes the files that were asked for. An empty name means no.
func (r *Result) Write(html, jsonFile, markdown string) error {
	if jsonFile != "" {
		b, err := json.MarshalIndent(r.data(), "", " ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(jsonFile, b, 0o644); err != nil {
			return err
		}
	}
	if html != "" {
		if err := r.html(html); err != nil {
			return err
		}
	}
	if markdown != "" {
		f, err := os.OpenFile(markdown, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString(r.markdown())
		return err
	}
	return nil
}

// number keeps milliseconds, and turns "never" into nothing, because JSON has no word for it.
func number(x float64) any {
	if math.IsInf(x, 0) {
		return nil
	}
	return math.Round(x*1000) / 1000
}

func spans(s []trial.Span) [][2]any {
	out := [][2]any{}
	for _, x := range s {
		out = append(out, [2]any{number(x.From), number(x.To)})
	}
	return out
}

type object = map[string]any

func (r *Result) data() object {
	rounds := []object{}
	for _, x := range r.Rounds {
		t := x.Timeline
		pods, lost, waited, reasons := []object{}, []object{}, []object{}, []object{}
		for _, p := range t.Pods {
			pods = append(pods, object{"name": p.Name, "ip": p.IP, "old": p.Old, "gets_traffic": spans(p.Sent), "listens": spans(p.Hears), "answers": spans(p.Works),
				"told_to_go": number(p.Told), "gone": number(p.Gone), "last_late_request": x.Finding.Late[p.Name]})
		}
		for _, l := range x.Finding.Lost {
			lost = append(lost, object{"at": number(l.At), "took": number(l.Took), "kind": l.Kind, "status": l.Status, "open_connection": l.Reused, "reason": l.Reason, "pod": l.Pod})
		}
		for _, w := range x.Finding.Waited {
			waited = append(waited, object{"at": number(w.At), "took": number(w.Took)})
		}
		remarks := []object{}
		for _, y := range x.Finding.Remarks {
			remarks = append(remarks, object{"id": y.ID, "says": y.Headline})
		}
		for _, y := range x.Finding.Reasons {
			reasons = append(reasons, object{"id": y.ID, "lost": y.Lost, "says": y.Headline, "evidence": y.Evidence})
		}
		rounds = append(rounds, object{"with_fix": x.Fixed, "what": t.What, "began_us": t.Began, "requests": len(t.Requests), "lost": len(x.Finding.Lost), "changed": number(t.Changed),
			"settled": number(t.Settled), "quiet": number(t.Quiet), "length": number(t.Length), "clock_error": number(t.Error), "pods": pods, "lost_requests": lost, "waited": waited, "reasons": reasons, "remarks": remarks, "sent_twice": x.Finding.Twice})
	}
	return object{"deployment": r.Deployment, "service": r.Service, "namespace": r.Namespace, "path": r.Path, "rate": r.Rate, "pods": r.Replicas,
		"copy": r.Copy, "rounds": rounds, "patch": r.Patch, "steps": r.Steps, "in_code": r.InCode, "proven": r.Proven()}
}
