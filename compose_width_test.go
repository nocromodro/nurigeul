package main

import (
	"strings"
	"testing"
)

func TestComposeTextareaFits80Columns(t *testing.T) {
	for _, want := range []string{
		"container-type: inline-size",
		`#compose-form textarea[name="body"]`,
		"calc((100cqw - 64px) / 48)",
		`cols="80"`,
	} {
		if !strings.Contains(htmlTemplate, want) {
			t.Errorf("template missing %q", want)
		}
	}
}
