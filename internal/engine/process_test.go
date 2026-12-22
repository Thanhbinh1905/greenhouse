package engine

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func signalExpectedProcess(pid int, signal syscall.Signal, expected func([]string, []byte, string) bool) (retErr error) {
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return fmt.Errorf("open pidfd for process %d: %w", pid, err)
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(pidfd)) }()
	proc := filepath.Join("/proc", fmt.Sprint(pid))
	args, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil {
		return fmt.Errorf("read process %d command: %w", pid, err)
	}
	env, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		return fmt.Errorf("read process %d environment: %w", pid, err)
	}
	executable, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil {
		return fmt.Errorf("read process %d executable: %w", pid, err)
	}
	argv := strings.Split(strings.TrimRight(string(args), "\x00"), "\x00")
	if !expected(argv, env, executable) {
		return fmt.Errorf("refusing to signal unexpected process %d: argv=%q", pid, argv)
	}
	if err := unix.PidfdSendSignal(pidfd, signal, nil, 0); err != nil {
		return fmt.Errorf("signal process %d: %w", pid, err)
	}
	return nil
}

func mustSignalExpectedProcess(t *testing.T, pid int, signal syscall.Signal, expected func([]string, []byte, string) bool) {
	t.Helper()
	if err := signalExpectedProcess(pid, signal, expected); err != nil {
		t.Fatal(err)
	}
}

func signalExpectedDaemon(t *testing.T, pid int, home string, signal syscall.Signal) {
	t.Helper()
	expectedExecutable := sharedFixtureBinary(t)
	mustSignalExpectedProcess(t, pid, signal, func(argv []string, env []byte, executable string) bool {
		return executable == expectedExecutable && len(argv) >= 2 && argv[1] == "daemon" && bytes.Contains(env, []byte("GREENHOUSE_HOME="+home+"\x00"))
	})
}
