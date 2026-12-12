// Package engine drives the container runtime (docker, nerdctl or podman) through its CLI, the one interface all three
// share. Every call is logged with its arguments (never secrets) and duration so failures can be read from the log.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

type Engine struct {
	Bin      string // docker | nerdctl | podman
	Platform string
	Security []string
	log      *slog.Logger
}

func New(bin, platform string, security []string) *Engine {
	return &Engine{Bin: bin, Platform: platform, Security: security, log: logx.For("engine")}
}

// Mount is a bind or volume mount; Source is a host path or a named volume.
type Mount struct {
	Source, Target string
	ReadOnly       bool
}

// RunSpec describes a long-lived session container.
type RunSpec struct {
	Name    string
	Image   string
	Labels  map[string]string
	Env     map[string]string
	Mounts  []Mount
	Ports   []string // host:container, e.g. 127.0.0.1:0:7380
	CPUs    string
	Memory  string
	User    string
	Command []string
}

func (e *Engine) run(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	start := time.Now()
	cmd := exec.CommandContext(ctx, e.Bin, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &out, &errb, stdin
	err := cmd.Run()
	lvl := slog.LevelDebug
	if err != nil {
		lvl = slog.LevelWarn
	}
	e.log.Log(ctx, lvl, "engine call", "event", "engine.exec", "args", redact(args), logx.Since(start), "err", errString(err), "stderr", tail(errb.String(), 400))
	if err != nil {
		return out.String(), fmt.Errorf("%s %s: %w: %s", e.Bin, args[0], err, tail(errb.String(), 400))
	}
	return out.String(), nil
}

// Run starts a detached container and returns its id.
func (e *Engine) Run(ctx context.Context, s RunSpec) (string, error) {
	args := []string{"run", "-d", "--name", s.Name}
	if e.Platform != "" {
		args = append(args, "--platform", e.Platform)
	}
	for _, o := range e.Security {
		args = append(args, "--security-opt", o)
	}
	for k, v := range s.Labels {
		args = append(args, "--label", k+"="+v)
	}
	for k, v := range s.Env {
		args = append(args, "-e", k+"="+v)
	}
	for _, m := range s.Mounts {
		v := m.Source + ":" + m.Target
		if m.ReadOnly {
			v += ":ro"
		}
		args = append(args, "-v", v)
	}
	for _, p := range s.Ports {
		args = append(args, "-p", p)
	}
	if s.CPUs != "" {
		args = append(args, "--cpus", s.CPUs)
	}
	if s.Memory != "" {
		args = append(args, "--memory", s.Memory)
	}
	if s.User != "" {
		args = append(args, "-u", s.User)
	}
	args = append(args, s.Image)
	args = append(args, s.Command...)
	out, err := e.run(ctx, nil, args...)
	return strings.TrimSpace(out), err
}

// Exec runs a command in a container as user and returns combined stdout; stdin optional.
func (e *Engine) Exec(ctx context.Context, name, user, workdir string, env map[string]string, stdin io.Reader, cmd ...string) (string, error) {
	args := []string{"exec"}
	if stdin != nil {
		args = append(args, "-i")
	}
	if user != "" {
		args = append(args, "-u", user)
	}
	if workdir != "" {
		args = append(args, "-w", workdir)
	}
	for k, v := range env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(append(args, name), cmd...)
	return e.run(ctx, stdin, args...)
}

// ExecStream runs a command and streams its output to w (for builds and long setup steps).
func (e *Engine) ExecStream(ctx context.Context, name, user, workdir string, env map[string]string, w io.Writer, cmd ...string) error {
	args := []string{"exec"}
	if user != "" {
		args = append(args, "-u", user)
	}
	if workdir != "" {
		args = append(args, "-w", workdir)
	}
	for k, v := range env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(append(args, name), cmd...)
	start := time.Now()
	c := exec.CommandContext(ctx, e.Bin, args...)
	c.Stdout, c.Stderr = w, w
	err := c.Run()
	e.log.Info("engine stream", "event", "engine.exec_stream", "args", redact(args), logx.Since(start), "err", errString(err))
	return err
}

func (e *Engine) Remove(ctx context.Context, name string) error {
	_, err := e.run(ctx, nil, "rm", "-f", name)
	return err
}

// Stats returns CPU % and memory usage of a running container (best effort).
func (e *Engine) Stats(ctx context.Context, name string) (map[string]string, error) {
	out, err := e.run(ctx, nil, "stats", "--no-stream", "--format", "{{json .}}", name)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	_ = json.Unmarshal([]byte(strings.TrimSpace(out)), &m)
	return m, nil
}

// Exists reports whether a container with that name exists (any state).
func (e *Engine) Exists(ctx context.Context, name string) bool {
	_, err := e.run(ctx, nil, "inspect", "--format", "{{.Id}}", name)
	return err == nil
}

// Port returns the host address a container port is published on.
func (e *Engine) Port(ctx context.Context, name, port string) (string, error) {
	out, err := e.run(ctx, nil, "port", name, port)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(strings.Split(out, "\n")[0]), nil
}

func redact(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if k, _, ok := strings.Cut(a, "="); ok && looksSecret(k) {
			a = k + "=<redacted>"
		}
		out[i] = a
	}
	return out
}

func looksSecret(k string) bool {
	k = strings.ToUpper(k)
	for _, s := range []string{"TOKEN", "SECRET", "PASSWORD", "KEY"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
}

func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
