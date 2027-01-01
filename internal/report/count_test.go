package report

import (
	"strings"
	"testing"

	"github.com/builtbyshailendra/drop-test/internal/trial"
	"github.com/builtbyshailendra/drop-test/internal/why"
)

func round(sent, lost int) Round {
	t := &trial.Timeline{What: "rollout", Requests: make([]trial.Request, sent)}
	return Round{Timeline: t, Finding: &why.Finding{Lost: make([]why.Lost, lost)}}
}

func TestCountSaysHowSureANoneIs(t *testing.T) {
	got := Count(round(2097, 0))
	if want := "0 of 2,097 requests were lost while a new version was rolled out. So the true share is very likely below 0.14%"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// With no request sent, "0 of 0 were lost" reads like a pass. It isn't one.
func TestCountWithNothingSentIsNotAPass(t *testing.T) {
	got := Count(round(0, 0))
	if strings.Contains(got, "were lost") || !strings.Contains(got, "nothing was measured") {
		t.Errorf("with no request sent, Count says %q", got)
	}
}

func TestMeasured(t *testing.T) {
	if Measured(round(0, 0)) {
		t.Error("a round with no request counts as measured")
	}
	if !Measured(round(10, 0)) {
		t.Error("a round with requests counts as not measured")
	}
	start := Round{Timeline: &trial.Timeline{What: "start"}, Finding: &why.Finding{}}
	if !Measured(start) {
		t.Error("pods that don't start are a finding, not a missing measurement")
	}
}
