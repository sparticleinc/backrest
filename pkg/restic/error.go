package restic

import (
	"bytes"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

const outputBufferLimit = 1000

type CmdError struct {
	Command string
	Err     error
}

func (e *CmdError) Error() string {
	m := fmt.Sprintf("command %q failed: %s", e.Command, e.Err.Error())
	return m
}

func (e *CmdError) Unwrap() error {
	return e.Err
}

func (e *CmdError) Is(target error) bool {
	_, ok := target.(*CmdError)
	return ok
}

// commandArgPattern matches flags whose value is itself a command line, which may embed credentials.
var commandArgPattern = regexp.MustCompile(`^((?:--password-command|--stdin-from-command|(?:(?:--option|-o)=?)?sftp\.command)=).+`)

// redactedCommand formats a command for logs and errors, which are shown in the UI.
func redactedCommand(cmd *exec.Cmd) string {
	parts := []string{cmd.Path}
	for i, arg := range cmd.Args {
		if i == 0 {
			continue
		}
		if prev := cmd.Args[i-1]; prev == "--password-command" || prev == "--stdin-from-command" {
			arg = "[redacted]"
		} else {
			arg = commandArgPattern.ReplaceAllString(arg, "${1}[redacted]")
		}
		parts = append(parts, arg)
	}
	return strings.Join(parts, " ")
}

// newCmdError creates a new error indicating that running a command failed.
func newCmdError(cmd *exec.Cmd, err error) *CmdError {
	shortCmd := redactedCommand(cmd)
	if len(shortCmd) > 100 {
		shortCmd = shortCmd[:100] + "..."
	}

	cerr := &CmdError{
		Command: shortCmd,
		Err:     err,
	}
	return cerr
}

type ErrorWithOutput struct {
	Err    error
	Output string
}

func (e *ErrorWithOutput) Error() string {
	return fmt.Sprintf("%v\nOutput:\n%s", e.Err, e.Output)
}

func (e *ErrorWithOutput) Unwrap() error {
	return e.Err
}

func (e *ErrorWithOutput) Is(target error) bool {
	_, ok := target.(*ErrorWithOutput)
	return ok
}

type errorMessageCollector struct {
	Output       *bytes.Buffer
	DroppedBytes int
}

func (e *errorMessageCollector) Write(p []byte) (int, error) {
	if e.Output == nil {
		e.Output = &bytes.Buffer{}
	}
	if e.Output.Len() >= outputBufferLimit {
		e.DroppedBytes += len(p)
		return len(p), nil
	}
	return e.Output.Write(p)
}

func (e *errorMessageCollector) AddOutputToError(err error) error {
	if e.Output == nil {
		return err
	}
	if e.DroppedBytes > 0 {
		return &ErrorWithOutput{
			Err:    err,
			Output: fmt.Sprintf("%s\n... %d bytes truncated ...", e.Output.String(), e.DroppedBytes),
		}
	}
	return &ErrorWithOutput{
		Err:    err,
		Output: e.Output.String(),
	}
}

func (e *errorMessageCollector) AddCmdOutputToError(cmd *exec.Cmd, err error) error {
	return newCmdError(cmd, e.AddOutputToError(err))
}
