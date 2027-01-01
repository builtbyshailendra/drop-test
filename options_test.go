package main

import (
	"strings"
	"testing"
)

// Options that can only give a meaningless run are refused before anything
// is created in the cluster.
func TestCheckOptions(t *testing.T) {
	good := options{rate: 100, keep: 10, do: "rollout", timeout: 5e9, wait: 60e9}
	if err := checkOptions(good); err != nil {
		t.Fatalf("the defaults are refused: %v", err)
	}
	for name, change := range map[string]func(*options){
		"no requests":           func(o *options) { o.rate = 0 },
		"negative rate":         func(o *options) { o.rate = -5 },
		"negative allowance":    func(o *options) { o.allow = -1 },
		"negative connections":  func(o *options) { o.keep = -1 },
		"negative replicas":     func(o *options) { o.replicas = -1 },
		"no time for an answer": func(o *options) { o.timeout = 0 },
		"no time for a change":  func(o *options) { o.wait = 0 },
		"an unknown change":     func(o *options) { o.do = "restart" },
	} {
		o := good
		change(&o)
		err := checkOptions(o)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.TrimSpace(err.Error()) == "" {
			t.Errorf("%s: refused without a reason", name)
		}
	}
}
