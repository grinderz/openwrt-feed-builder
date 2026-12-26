package feedbuilder

import "testing"

//nolint:paralleltest // changes the process-wide colour setting
func TestColorSelection(t *testing.T) {
	previous := termStyle

	t.Cleanup(func() { termStyle = previous })

	SetColor(false)

	if got := Fail(); got != "ERROR:" {
		t.Errorf("plain error label: got %q", got)
	}

	SetColor(true)

	if got := warnLabel(); got != "\x1b[33mWARNING:\x1b[0m" {
		t.Errorf("forced colour: got %q", got)
	}

	if got := Bold(Cyan("::")); got != "\x1b[1m\x1b[36m::\x1b[0m\x1b[0m" {
		t.Errorf("nested styles: got %q", got)
	}

	SetColor(false)

	if got := Green("==>"); got != "==>" {
		t.Errorf("disabled colour: got %q", got)
	}
}
