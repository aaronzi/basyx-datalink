// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	workerArg = "lua-worker" // the first argument of a worker process
	// startLimit bounds the start of a worker, which takes milliseconds.
	startLimit = 10 * time.Second
	// maxReply bounds what a transformation makes DataLink itself hold.
	maxReply = 4 << 20
	maxError = 8 << 10
	// maxCached bounds the source of the transformations a worker keeps
	// compiled.
	maxCached = 512 << 10
)

// Workers evaluate transformations in processes of their own, each with a
// limit for the memory it takes on top of what an idle one has, so that a
// transformation that exceeds it can not take DataLink down. A worker is this program, started again; see ServeWorker.
type Workers struct {
	memory int64
	log    *slog.Logger
	busy   chan struct{} // holds a token per evaluation, up to the number of workers
	closed chan struct{}
	mu     sync.Mutex
	idle   []*worker // the last used at the end, so that few workers serve a light load
}

// NewWorkers gives up to n workers with a memory limit in bytes each, or
// without one if it is 0. They start when they are first needed.
func NewWorkers(n int, memory int64, log *slog.Logger) *Workers {
	if memory > 0 && !limitsMemory {
		log.Warn("the memory of Lua transformations is limited only on Linux")
	}
	return &Workers{memory: memory, log: log, busy: make(chan struct{}, n), closed: make(chan struct{})}
}

// Close ends the workers after the evaluations that still run. Later
// evaluations fail.
func (w *Workers) Close() {
	close(w.closed)
	for range cap(w.busy) {
		w.busy <- struct{}{}
	}
	for _, p := range w.idle {
		p.stop()
	}
}

func (w *Workers) run(ctx context.Context, source string, limits Limits, sources map[string]any) (map[string]any, error) {
	select {
	case w.busy <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("lua: %w", ctx.Err())
	case <-w.closed:
		return nil, errors.New("lua: DataLink is stopping")
	}
	defer func() { <-w.busy }()
	request, err := encodeRequest(source, limits, sources)
	if err != nil {
		return nil, err
	}
	p, used := w.takeIdle()
	for {
		if !used {
			if p, err = startWorker(ctx, w.memory); err != nil {
				return nil, fmt.Errorf("lua: start a worker process: %w", err)
			}
		}
		start := time.Now()
		reply, err := p.evaluate(ctx, limits.watchdog(), request)
		roundTrip := time.Since(start)
		if err == nil {
			w.mu.Lock()
			w.idle = append(w.idle, p)
			w.mu.Unlock()
			return decodeReply(reply, limits, roundTrip)
		}
		reason := p.stop()
		switch {
		case ctx.Err() != nil:
			return nil, fmt.Errorf("lua: %w", ctx.Err())
		case errors.Is(err, errOverrun):
			return nil, limits.watchdogError(reply, roundTrip)
		}
		w.log.Debug("a Lua worker process ended", "error", err, "reason", reason)
		// What earlier evaluations left in a used worker, or its death while
		// it was idle, is not this transformation's fault.
		if !used {
			return nil, fmt.Errorf("lua: the worker process ended, most likely because the transformation needs more than the memory limit of %d MiB (lua.memoryLimitMiB)", w.memory>>20)
		}
		used = false
	}
}

func (l Limits) watchdog() time.Duration { return 2 * l.Timeout }

func (l Limits) watchdogError(reply []byte, roundTrip time.Duration) error {
	elapsed, cpu, _ := decodeDeadline(reply)
	return fmt.Errorf("lua: worker response deadline exceeded (watchdog %s, lua.timeout %s) "+
		"roundTrip=%s workerElapsed=%s workerCPU=%s workerTerminated=true",
		l.watchdog(), l.Timeout, roundTrip, elapsed, cpu)
}

func (w *Workers) takeIdle() (*worker, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.idle) == 0 {
		return nil, false
	}
	p := w.idle[len(w.idle)-1]
	w.idle = w.idle[:len(w.idle)-1]
	return p, true
}

// worker is DataLink's side of a worker process.
type worker struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr *head
}

func startWorker(ctx context.Context, memory int64) (*worker, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	p := &worker{cmd: exec.Command(path, workerArg, strconv.FormatInt(memory, 10)), stderr: &head{}}
	// Nothing of DataLink's environment, which can hold credentials. Without
	// huge pages, a worker gives released memory back for good.
	p.cmd.Env = []string{"GOTRACEBACK=none", "GODEBUG=disablethp=1"}
	p.cmd.Stderr = p.stderr
	if p.in, err = p.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p.out = bufio.NewReader(out)
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	// The worker greets with an empty frame, so that its start does not
	// count towards the time limit of an evaluation.
	if err := p.within(ctx, startLimit, func() error { _, err := readFrame(p.out, 0); return err }); err != nil {
		return nil, fmt.Errorf("%w: %s", err, p.stop())
	}
	return p, nil
}

var errOverrun = errors.New("the time limit was exceeded")

// within runs f, which reads and writes the worker's pipes, and kills the
// worker if f takes longer than the limit or the context ends.
func (p *worker) within(ctx context.Context, limit time.Duration, f func() error) error {
	timer := time.AfterFunc(limit, func() { _ = p.cmd.Process.Kill() })
	stop := context.AfterFunc(ctx, func() { _ = p.cmd.Process.Kill() })
	err := f()
	// Also if f succeeded: a worker killed just after its reply is of no use.
	inTime, live := timer.Stop(), stop()
	switch {
	case !live:
		return ctx.Err()
	case !inTime:
		return errOverrun
	}
	return err
}

func (p *worker) evaluate(ctx context.Context, limit time.Duration, request []byte) (reply []byte, err error) {
	err = p.within(ctx, limit, func() error {
		if err := writeFrame(p.in, request); err != nil {
			return err
		}
		reply, err = readFrame(p.out, maxReply)
		return err
	})
	return reply, err
}

// stop ends the worker and gives the start of what it wrote to stderr.
func (p *worker) stop() string {
	_ = p.cmd.Process.Kill()
	err := p.cmd.Wait()
	line, _, _ := strings.Cut(p.stderr.String(), "\n")
	return strings.TrimSpace(fmt.Sprint(err, " ", line))
}

// head keeps the first KiB written to it.
type head struct{ bytes.Buffer }

func (h *head) Write(b []byte) (int, error) {
	h.Buffer.Write(b[:min(len(b), max(0, 1<<10-h.Len()))])
	return len(b), nil
}

// ServeWorker evaluates transformations until its input ends, and then
// exits, if this process was started as a worker. Every program that uses
// Workers, tests included, calls it first.
func ServeWorker() {
	if len(os.Args) != 3 || os.Args[1] != workerArg {
		return
	}
	// A signal to the process group is for DataLink, which ends its workers.
	signal.Ignore(os.Interrupt, syscall.SIGTERM)
	if err := serve(os.Args[2], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func serve(memory string, stdin io.Reader, out io.Writer) error {
	limit, err := strconv.ParseInt(memory, 10, 64)
	if err != nil {
		return err
	}
	runtime.GOMAXPROCS(2) // one evaluation at a time and the garbage collector
	if limit > 0 {
		// The collector works harder from half the limit on, since what the
		// runtime maps and can not reuse at once counts too.
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		debug.SetMemoryLimit(int64(m.Sys-m.HeapReleased) + limit/2)
		if err := limitMemory(uint64(limit)); err != nil {
			return fmt.Errorf("limit the memory: %w", err)
		}
	}
	if err := writeFrame(out, nil); err != nil {
		return err
	}
	in := bufio.NewReader(stdin)
	scripts, cached := map[string]*Script{}, 0
	for {
		request, err := readFrame(in, 1<<32-1)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		start, cpu := time.Now(), processCPU()
		source, limits, sources, err := decodeRequest(request)
		if err != nil {
			return err
		}
		s := scripts[source]
		if s == nil {
			if s, err = Compile(source, limits); err != nil {
				return err // DataLink compiled it before
			}
			if cached += len(source); cached > maxCached {
				clear(scripts)
				cached = len(source)
			}
			scripts[source] = s
		}
		// The cache is keyed by source. Limits belong to the current request.
		s.limits = limits
		results, err := s.run(context.Background(), sources)
		var reply []byte
		if errors.Is(err, context.DeadlineExceeded) {
			elapsed := time.Since(start)
			if cpu >= 0 {
				cpu = processCPU() - cpu
			}
			reply = encodeDeadline(elapsed, cpu)
		} else {
			reply = encodeReply(results, err)
		}
		if err := writeFrame(out, reply); err != nil {
			return err
		}
	}
}

func writeFrame(w io.Writer, b []byte) error {
	_, err := w.Write(append(binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(b)), uint32(len(b))), b...))
	return err
}

func readFrame(r io.Reader, limit uint32) ([]byte, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n > limit {
		return nil, fmt.Errorf("a message of %d bytes, more than %d", n, limit)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}
