package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"log/syslog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kronael/hive/api"
	"github.com/kronael/hive/auth"
	"github.com/kronael/hive/job"
)

const (
	jobNetwork   = "hive"
	registryAddr = "127.0.0.1:5000"
	runtimeName  = "runsc"
	stopTime     = job.FinishTime + 10*time.Second
)

type config struct {
	Domain, JWKSURL, Socket, SSHCA, SSHHostKey string
}

func readConfig(getenv func(string) string) (config, error) {
	var c config
	for _, v := range []struct {
		name string
		dst  *string
	}{
		{"HIVE_DOMAIN", &c.Domain},
		{"HIVE_JWKS_URL", &c.JWKSURL},
		{"HIVE_SOCKET", &c.Socket},
		{"HIVE_SSH_CA", &c.SSHCA},
		{"HIVE_SSH_HOST_KEY", &c.SSHHostKey},
	} {
		if *v.dst = getenv(v.name); *v.dst == "" {
			return config{}, fmt.Errorf("%s is not set", v.name)
		}
	}
	if _, err := auth.NewVerifier(c.JWKSURL, c.Domain); err != nil {
		return config{}, fmt.Errorf("HIVE_JWKS_URL: %w", err)
	}
	return c, nil
}

func dockerConfig() job.Config {
	return job.Config{Network: jobNetwork, Registry: registryAddr, Runtime: runtimeName}
}

func run(ctx context.Context, cfg config, jobs api.Jobs) error {
	verify, err := auth.NewVerifier(cfg.JWKSURL, cfg.Domain)
	if err != nil {
		return err
	}
	keyPEM, err := os.ReadFile(cfg.SSHCA)
	if err != nil {
		return err
	}
	ca, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return fmt.Errorf("%s: %w", cfg.SSHCA, err)
	}
	hostLine, err := os.ReadFile(cfg.SSHHostKey)
	if err != nil {
		return err
	}
	fields := strings.Fields(string(hostLine))
	if len(fields) < 2 {
		return fmt.Errorf("%s: want <key type> <key>", cfg.SSHHostKey)
	}
	srv := &api.Server{
		Verify:  verify,
		Jobs:    jobs,
		Domain:  cfg.Domain,
		SSHCA:   ca,
		HostKey: fields[0] + " " + fields[1],
	}
	if err := os.Remove(cfg.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{Handler: srv.Handler(), BaseContext: func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	done := make(chan error, 1)
	go func() { done <- httpSrv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), stopTime)
	defer cancel()
	return httpSrv.Shutdown(stop)
}

func enter(ctx context.Context, owner string) error {
	parent := os.Getppid()
	docker, err := job.NewDocker(ctx, dockerConfig())
	if err != nil {
		return err
	}
	_, tty := os.LookupEnv("SSH_TTY")
	original := os.Getenv("SSH_ORIGINAL_COMMAND")
	name, command, _ := strings.Cut(original, " ")
	syslogger, err := syslog.New(syslog.LOG_INFO|syslog.LOG_LOCAL3, "hive")
	if err != nil {
		return err
	}
	audit := slog.New(slog.NewJSONHandler(syslogger, nil)).With("owner", owner, "job", name, "command", command,
		"ppid", parent, "ssh_connection", os.Getenv("SSH_CONNECTION"))
	argv, err := api.EnterCommand(ctx, docker, owner, name, command, tty)
	if err != nil {
		audit.Warn("job_enter", "err", err.Error())
		return err
	}
	audit.Info("job_enter")
	runtime.LockOSThread()
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_PDEATHSIG, uintptr(syscall.SIGKILL), 0); errno != 0 {
		return errno
	}
	if parent == 1 || os.Getppid() != parent {
		return errors.New("the session ended before the command started")
	}
	return syscall.Exec(argv[0], argv, os.Environ())
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if len(os.Args) == 3 && os.Args[1] == "enter" {
		if err := enter(ctx, os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := serve(ctx); err != nil {
		slog.Error("hive", "err", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context) error {
	cfg, err := readConfig(os.Getenv)
	if err != nil {
		return err
	}
	docker, err := job.NewDocker(ctx, dockerConfig())
	if err != nil {
		return err
	}
	if err := docker.Settle(ctx); err != nil {
		slog.Error("settle", "err", err)
	}
	return run(ctx, cfg, docker)
}
