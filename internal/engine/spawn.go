package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	startupLog         = "greenhouse-startup"
	startupLogVariable = "GREENHOUSE_STARTUP_LOG"
)

var (
	errStateHomeOwned = errors.New("daemon already owns state home")
	sessionVariable   = regexp.MustCompile(`^(POSSE_|HERDR_|CLAUDE_CODE_(SESSION|CHILD|MESSAGING|STARTER)_|(CLAUDECODE|CLAUDE_CODE_ENTRYPOINT|CLAUDE_CODE_EXECPATH|CLAUDE_PID|CLAUDE_EFFORT|AI_AGENT|CODEX_THREAD_ID|GREENHOUSE_HOME)=)`)
	unitVariable      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func startDaemon(h string) (net.Conn, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	fd, err := unix.MemfdCreate(startupLog, unix.MFD_CLOEXEC)
	if err != nil {
		return nil, err
	}
	causes := os.NewFile(uintptr(fd), startupLog)
	defer func() { _ = causes.Close() }()
	startupEnv := fmt.Sprintf("%s=/proc/%d/fd/%d", startupLogVariable, os.Getpid(), fd)
	env, unitErr := append(os.Environ(), "GREENHOUSE_HOME="+h, startupEnv), error(nil)
	taskTemp := os.Getenv("POSSE_TASK_TEMP")
	forTest := strings.Contains(strings.Join(env, "\n"), "\nGREENHOUSE_TEST_")
	taskOwnsHome := taskTemp != "" && strings.HasPrefix(h, taskTemp+"/")
	if !forTest && !taskOwnsHome {
		env = append(sharedDaemonEnv(h, taskTemp), startupEnv)
		// Without lingering, logout stops the user manager's units but not an SSH
		// session's setsid processes, so only a caller under the manager uses a unit.
		cgroup, _ := os.ReadFile("/proc/self/cgroup")
		// The second try covers a unit that was still stopping during the first.
		for try := 0; try < 2 && strings.Contains(string(cgroup), "/user@"); try++ {
			if unitErr = startDaemonUnit(h, exe, env); unitErr != nil {
				break
			}
			if c := awaitDaemon(h, nil); c != nil {
				return c, nil
			}
			unitErr = errors.New("the systemd unit did not keep a daemon running")
		}
	}
	cmd := exec.Command(exe, "daemon")
	cmd.Dir, cmd.Env = "/", env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if path := os.Getenv("GREENHOUSE_TEST_DAEMON_LOG"); path != "" {
		log, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		defer func() { _ = log.Close() }()
		cmd.Stdout, cmd.Stderr = log, log
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, unitErr)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	if c := awaitDaemon(h, exited); c != nil {
		return c, nil
	}
	data := make([]byte, 4096)
	n, _ := causes.ReadAt(data, 0)
	cause, _, _ := strings.Cut(string(data[:n]), "\x00")
	if cause == "" {
		cause = "no cause was recorded; another client may have started it at the same time, so try again"
	}
	err = fmt.Errorf("it did not start with state home %s: %s", h, cause)
	if unitErr != nil {
		err = fmt.Errorf("%w (systemd: %w)", err, unitErr)
	}
	return nil, fmt.Errorf("%w; fix the cause, or if this sandbox cannot write the state home, run `greenhouse axi inspect` once in a terminal outside it", err)
}

func startDaemonUnit(h, exe string, env []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = env
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	unit := "greenhouse-" + Digest(h)[:12] + ".service"
	// By default systemd kills the executors when the daemon dies, and the daemon
	// when an executor runs out of memory.
	args := []string{"--user", "--quiet", "--collect", "--unit=" + unit, "-p", "KillMode=process", "-p", "OOMPolicy=continue", "-p", "WorkingDirectory=/"}
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); unitVariable.MatchString(name) {
			args = append(args, "--setenv="+name) // Values in arguments would expose secrets to other users.
		}
	}
	err := run("systemd-run", append(args, "--", exe, "daemon")...)
	// systemd-run refuses a unit that another client started or whose executors still run.
	if err != nil && run("systemctl", "--user", "start", unit) == nil {
		return nil
	}
	return err
}

func sharedDaemonEnv(h, taskTemp string) []string {
	private := func(value string) bool { return strings.Contains(value+"/", "/harness-home/") }
	env := []string{"GREENHOUSE_HOME=" + h}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if name == "PATH" {
			var dirs []string
			for _, dir := range filepath.SplitList(value) {
				if !private(dir) {
					dirs = append(dirs, dir)
				}
			}
			entry = "PATH=" + strings.Join(dirs, ":")
		} else if sessionVariable.MatchString(entry) || private(value) || taskTemp != "" && strings.Contains(value, taskTemp) {
			continue
		}
		env = append(env, entry)
	}
	return env
}

func awaitDaemon(h string, exited <-chan struct{}) net.Conn {
	watched, check := exited != nil, time.Now().Add(2*time.Second)
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if c, err := net.DialTimeout("unix", filepath.Join(h, "socket"), 100*time.Millisecond); err == nil {
			return c
		}
		select {
		case <-exited:
			watched, exited, check = false, nil, time.Now()
		default:
		}
		if !watched && !time.Now().Before(check) {
			if !daemonHoldsLock(h) {
				return nil
			}
			check = time.Now().Add(2 * time.Second)
		}
	}
	return nil
}

func daemonHoldsLock(h string) bool {
	f, err := os.Open(filepath.Join(h, "lock"))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

func reportStartupFailure(failure error) {
	path := os.Getenv(startupLogVariable)
	// A reused PID could point the path at an unrelated file.
	if link, _ := os.Readlink(path); !strings.HasPrefix(link, "/memfd:"+startupLog) {
		return
	}
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		_, _ = f.WriteString(failure.Error() + "\x00")
		_ = f.Close()
	}
}
