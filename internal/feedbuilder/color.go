package feedbuilder

// Terminal output speaks the visual language a package manager taught
// everyone's eyes (yay/pacman):
//
//	::  bold cyan — a phase or a section header
//	==> bold green — one source inside a batch
//	WARNING: / ERROR: — yellow and red, with the colon, at the start
//	dim — hints and side notes; plain indented text for details
//
// Colour is decided once per process (flags, then the terminal).

import (
	"fmt"
	"os"

	"github.com/grinderz/go-libs/libterm"
)

var termStyle libterm.Style //nolint:gochecknoglobals // one terminal per process

// SetColor fixes whether output is coloured.
func SetColor(on bool) { termStyle = libterm.New(on) }

// AutoColor follows stdout and the terminal environment.
func AutoColor() bool { return libterm.AutoColor() }

// Bold, Dim, Red, Green, Yellow and Cyan wrap text in one ANSI style.
func Bold(text string) string   { return termStyle.Bold(text) }
func Dim(text string) string    { return termStyle.Dim(text) }
func Red(text string) string    { return termStyle.Red(text) }
func Green(text string) string  { return termStyle.Green(text) }
func Yellow(text string) string { return termStyle.Yellow(text) }
func Cyan(text string) string   { return termStyle.Cyan(text) }

// Fail is the error label.
func Fail() string { return Red("ERROR:") }

func warnLabel() string { return Yellow("WARNING:") }

// phasef prints a section header: ":: title".
func phasef(format string, args ...any) {
	fmt.Println(Bold(Cyan("::")) + " " + Bold(fmt.Sprintf(format, args...)))
}

// sourceLinef prints one source's status: "==> name: message".
func sourceLinef(name, format string, args ...any) {
	fmt.Println(Bold(Green("==>")) + " " + Bold(name) + ": " + fmt.Sprintf(format, args...))
}

// warnf prints a warning to stderr.
func warnf(format string, args ...any) {
	fmt.Fprintln(os.Stderr, warnLabel()+" "+fmt.Sprintf(format, args...))
}

// problemf prints an indented per-item problem to stderr ("  ! ...").
func problemf(format string, args ...any) {
	fmt.Fprintln(os.Stderr, "  "+Yellow("!")+" "+fmt.Sprintf(format, args...))
}
