package restic

import (
	"os/exec"
	"strings"
	"testing"
)

func TestRedactedCommand(t *testing.T) {
	got := redactedCommand(exec.Command("/bin/restic", "backup", "--no-cache",
		"--password-command=cat s3cret", "--password-command", "s3cret",
		"--option=sftp.command=sshpass -p s3cret", "-o", "sftp.command=s3cret",
		"-o", "sftp.args=-oBatchMode=yes"))
	if strings.Contains(got, "s3cret") {
		t.Errorf("command leaks a secret: %q", got)
	}
	for _, want := range []string{"/bin/restic backup --no-cache", "sftp.args=-oBatchMode=yes"} {
		if !strings.Contains(got, want) {
			t.Errorf("command %q should contain %q", got, want)
		}
	}
}
