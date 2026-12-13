package imagecheck

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// CI runners act on command sequences in a step's output, and the job summary
// is Markdown. Everything the project wrote passes through here first.

// quoted puts a label value on one line. The escaped # keeps the text equal as
// JSON and stops a runner from reading it as a command.
func quoted(value string) string {
	line := strconv.QuoteToASCII(value)
	if argv, err := ParseLabel(value); err == nil {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(argv) == nil {
			line = strings.TrimSuffix(b.String(), "\n")
		}
	}
	return strings.ReplaceAll(line, "#", `\u0023`)
}

// oneLine makes a tool's message safe to put in an error.
func oneLine(text string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(plain(text)), " "), "##[", "# #[")
}

func plain(text string) string {
	text = strings.ToValidUTF8(text, "?")
	return strings.Map(func(c rune) rune {
		if c == '\n' || c == '\t' || c >= ' ' && c < 0x7f || c > 0x9f && c != '\u2028' && c != '\u2029' {
			return c
		}
		return -1
	}, text)
}

func (r *Report) headline() []string {
	lines := []string{"Image check " + r.Outcome}
	if r.Command != "" {
		lines = append(lines, "Command: "+quoted(r.Command))
	}
	if r.Reason != nil {
		switch *r.Reason {
		case MissingLabel:
			lines = append(lines, "Reason: the image has no "+Label+" label. Name its check in the Dockerfile.")
		case MalformedLabel:
			lines = append(lines, "Reason: "+r.Problem)
		case Timeout:
			lines = append(lines, fmt.Sprintf("Reason: no exit within %s", Budget))
		default:
			lines = append(lines, fmt.Sprintf("Reason: exit code %d", *r.ExitCode))
		}
	}
	if r.OutOfMem {
		lines = append(lines, "The check exceeded its "+memory+" memory limit.")
	}
	if r.DurationMS != nil {
		lines = append(lines, fmt.Sprintf("Duration: %d ms", *r.DurationMS))
	}
	return lines
}

func (r *Report) showStderr() string {
	if r.Passed() {
		return ""
	}
	return strings.TrimRight(plain(r.Stderr), "\n")
}

// Log renders the report for a terminal or a CI log.
func (r *Report) Log() string {
	lines := r.headline()
	if text := r.showStderr(); text != "" {
		lines = append(lines, "Standard error, last part:")
		for line := range strings.SplitSeq(strings.ReplaceAll(text, "##[", "# #["), "\n") {
			lines = append(lines, "  | "+line)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// Summary renders the report as Markdown for a job summary.
func (r *Report) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "### %s\n\n%s\n", r.headline()[0], fenced(strings.Join(r.headline()[1:], "\n")))
	if text := r.showStderr(); text != "" {
		fmt.Fprintf(&b, "\nStandard error, last part:\n\n%s\n", fenced(text))
	}
	return b.String()
}

func fenced(text string) string {
	longest, current := 0, 0
	for _, c := range text {
		if c == '`' {
			current++
			longest = max(longest, current)
		} else {
			current = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + "text\n" + text + "\n" + fence
}
