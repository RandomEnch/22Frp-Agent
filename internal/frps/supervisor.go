package frps

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ansiRe 清理 frps 控制台输出的颜色转义，便于结构化日志与排障。
var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Status 是 frps 子进程的运行状态快照。
type Status struct {
	Running   bool      `json:"running"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
	Restarts  int       `json:"restarts"`
	LastError string    `json:"last_error,omitempty"`
	LastLogs  []string  `json:"last_logs,omitempty"`
}

// Supervisor 负责启动、守护并在崩溃后重启 frps。
//
// 单 frps 是节点级单点，因此这里的重启要足够激进：1s 起，最长 30s 退避；
// 正常退出（ctx 取消）走 SIGTERM + 5s 兜底 SIGKILL，保证端口及时释放。
type Supervisor struct {
	bin    string
	config string
	log    *slog.Logger

	mu        sync.RWMutex
	cmd       *exec.Cmd
	running   bool
	pid       int
	startedAt time.Time
	restarts  int
	lastErr   string
	ring      *ring

	BeforeStart func() error
}

// NewSupervisor 创建守护器。
func NewSupervisor(bin, cfgPath string, log *slog.Logger) *Supervisor {
	return &Supervisor{bin: bin, config: cfgPath, log: log, ring: newRing(80)}
}

// Run 阻塞运行直至 ctx 取消；返回时子进程已退出。
func (s *Supervisor) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}

		started := time.Now()
		err := s.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}

		s.mu.Lock()
		s.running = false
		s.pid = 0
		s.restarts++
		if err != nil {
			s.lastErr = err.Error()
		}
		s.mu.Unlock()

		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		s.log.Warn("frps 已退出，准备重启", "error", e2s(err), "backoff", backoff.String())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(30*time.Second, backoff*2)
	}
}

// runOnce 启动一次子进程并等待其退出。
func (s *Supervisor) runOnce(ctx context.Context) error {
	if s.BeforeStart != nil {
		if err := s.BeforeStart(); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, s.bin, "-c", s.config)
	cmd.SysProcAttr = sysProcAttr()
	cmd.Cancel = func() error { return terminateProcess(cmd) }
	cmd.WaitDelay = 5 * time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("接入 frps stdout 失败: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("接入 frps stderr 失败: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 frps 失败: %w", err)
	}

	s.mu.Lock()
	s.cmd = cmd
	s.running = true
	s.pid = cmd.Process.Pid
	s.startedAt = time.Now()
	s.mu.Unlock()
	s.log.Info("frps 已启动", "pid", cmd.Process.Pid, "config", s.config)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); s.pump(stdout) }()
	go func() { defer wg.Done(); s.pump(stderr) }()

	err = cmd.Wait()
	wg.Wait()
	return err
}

// pump 把 frps 输出逐行转成结构化日志，并保留最近若干行供排障。
func (s *Supervisor) pump(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := ansiRe.ReplaceAllString(strings.TrimSpace(sc.Text()), "")
		if line == "" {
			continue
		}
		s.ring.add(line)
		switch {
		case strings.Contains(line, "[E]"), strings.Contains(line, "error"), strings.Contains(line, "panic"):
			s.log.Error("frps", "line", line)
		case strings.Contains(line, "[W]"), strings.Contains(line, "warn"):
			s.log.Warn("frps", "line", line)
		default:
			s.log.Debug("frps", "line", line)
		}
	}
}

// Status 返回当前状态快照。
func (s *Supervisor) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return Status{
		Running:   s.running,
		PID:       s.pid,
		StartedAt: s.startedAt,
		Restarts:  s.restarts,
		LastError: s.lastErr,
		LastLogs:  s.ring.list(),
	}
}

// ErrNotRunning 表示 frps 当前没有在运行。
var ErrNotRunning = errors.New("frps 未在运行")

// ring 是固定长度的日志环形缓冲。
type ring struct {
	mu   sync.Mutex
	buf  []string
	max  int
	next int
}

func newRing(max int) *ring { return &ring{max: max, buf: make([]string, 0, max)} }

func (r *ring) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) < r.max {
		r.buf = append(r.buf, s)
		return
	}
	r.buf[r.next] = s
	r.next = (r.next + 1) % r.max
}

func (r *ring) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.buf))
	out = append(out, r.buf[r.next:]...)
	out = append(out, r.buf[:r.next]...)
	return out
}

func e2s(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
