package judge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// MaxAcceptanceCommand caps a subcontract's acceptance command.
const MaxAcceptanceCommand = 300

// AcceptanceResult is the outcome of a subcontract's acceptance command.
type AcceptanceResult struct {
	ExitCode int
	Output   string // combined output, truncated by the runner
}

// ValidateAcceptanceCommand checks a subcontract's acceptance command: it
// must be non-empty, at most MaxAcceptanceCommand bytes, and must not
// reference /judge.
func ValidateAcceptanceCommand(cmd string) error {
	switch {
	case strings.TrimSpace(cmd) == "":
		return errors.New("acceptance_command is empty")
	case len(cmd) > MaxAcceptanceCommand:
		return fmt.Errorf("acceptance_command is longer than %d bytes", MaxAcceptanceCommand)
	case strings.ContainsRune(cmd, 0):
		return errors.New("acceptance_command contains a NUL byte")
	case strings.Contains(cmd, "/judge"):
		return errors.New("acceptance_command may not reference /judge")
	}
	return nil
}

// RunAcceptance runs a subcontract's acceptance command from /work on a
// commit's tree, in a fresh judge container without hidden tests. Only the
// exit code is trusted.
func (j *Judge) RunAcceptance(ctx context.Context, commit, command string) (AcceptanceResult, error) {
	if err := ValidateAcceptanceCommand(command); err != nil {
		return AcceptanceResult{}, err
	}
	dir, err := j.exportTree(ctx, commit)
	if err != nil {
		return AcceptanceResult{}, err
	}
	defer os.RemoveAll(dir)
	outs, err := j.o.Runner.Run(ctx, RunSpec{Tree: dir, NoHidden: true,
		Execs: []Exec{{Cmd: "cd /work || exit 125\n" + command, Report: "acceptance.xml"}}})
	if err != nil {
		return AcceptanceResult{}, err
	}
	if len(outs) != 1 {
		return AcceptanceResult{}, fmt.Errorf("judge: runner returned %d results for 1 command", len(outs))
	}
	return AcceptanceResult{ExitCode: outs[0].ExitCode, Output: string(outs[0].Output)}, nil
}
