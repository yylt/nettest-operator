/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command http-executor runs the HTTP test cases of one round. It reads its
// configuration from a file, writes NETTEST_RESULT records to stdout, and
// imprints nothing else on the result stream. It never talks to a Kubernetes
// API server.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yylt/nettest-operator/internal/httpexec"
	"github.com/yylt/nettest-operator/internal/protocol"
)

func main() {
	if err := run(); err != nil {
		// Diagnostics belong on stderr so that the stdout result stream stays a
		// pure record stream.
		fmt.Fprintf(os.Stderr, "http-executor: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		configPath = flag.String("config", "/etc/nettest/run.json", "Path of the run configuration.")
		timeout    = flag.Duration("timeout", 0, "Optional overall timeout. Zero defers to the Job deadline.")
	)
	flag.Parse()

	raw, err := os.ReadFile(*configPath)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	var cfg protocol.RunConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	runner, err := httpexec.NewRunner()
	if err != nil {
		return fmt.Errorf("build runner: %w", err)
	}

	emitter := &emitter{
		runID:        cfg.RunID,
		sourceUID:    cfg.SourceUID,
		configDigest: cfg.ConfigDigest,
	}

	summary := runner.Run(ctx, &cfg)

	// Per-case records are emitted as the run completes so that a crash later
	// in the process still leaves the finished cases readable.
	for i := range summary.Cases {
		c := summary.Cases[i]
		if err := emitter.emit(protocol.ResultRecord{
			Type: protocol.RecordCaseCompleted,
			Case: &c,
		}); err != nil {
			return err
		}
	}
	if err := emitter.emit(protocol.ResultRecord{
		Type: protocol.RecordRunCompleted,
		Run:  &summary,
	}); err != nil {
		return err
	}

	// HTTP status codes are observations, not process failures: the exit code
	// never replaces the result protocol. A non-zero exit is reserved for the
	// executor being unable to produce a verdict at all.
	return nil
}

type emitter struct {
	runID        string
	sourceUID    string
	configDigest string
	seq          int
}

func (e *emitter) emit(r protocol.ResultRecord) error {
	e.seq++
	r.Version = protocol.Version
	r.RunID = e.runID
	r.SourceUID = e.sourceUID
	r.ConfigDigest = e.configDigest
	r.Seq = e.seq

	line, err := protocol.MarshalRecord(r)
	if err != nil {
		return err
	}
	if _, err := os.Stdout.Write(line); err != nil {
		return fmt.Errorf("write result record: %w", err)
	}
	return nil
}

// ensure the time package stays referenced when timeout handling changes.
var _ = time.Second
