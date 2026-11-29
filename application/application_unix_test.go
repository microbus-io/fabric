//go:build unix

/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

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

package application

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/testarossa"
)

func TestApplication_RunSIGTERMDuringStartup(t *testing.T) {
	// No parallel - Setting envars and handling signals
	assert := testarossa.For(t)

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	// Keep the signal from ending the test binary, whatever Run does with its own handler
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)

	alpha, beta, entered := newSlowStartingApp("run.sigterm.application")
	app := New()
	app.Add(alpha)
	app.Add(beta)

	done := make(chan error, 1)
	go func() {
		done <- app.Run()
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("startup did not reach the second group")
	}
	assert.True(alpha.IsStarted())

	err := syscall.Kill(os.Getpid(), syscall.SIGTERM)
	assert.NoError(err)
	select {
	case err := <-done:
		assert.Error(err)
	case <-time.After(8 * time.Second):
		t.Fatal("run did not return")
	}
	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())
}

// runSignalChild runs an app in a subprocess of the test binary, in the given mode, sends it signals as the
// signal func decides on each line the child prints, and returns the child's exit code and the lines it printed.
func runSignalChild(
	t *testing.T, testName string, mode string, onLine func(line string, signal func()),
) (exitCode int, lines []string) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(),
		"MICROBUS_TEST_SIGNAL_MODE="+mode,
		"MICROBUS_DEPLOYMENT="+connector.TESTING,
		"MICROBUS_PLANE="+utils.RandomIdentifier(12),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	err = cmd.Start()
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		lines = append(lines, line)
		onLine(line, func() {
			cmd.Process.Signal(syscall.SIGTERM)
		})
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		t.Fatalf("the subprocess did not end: %v", lines)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), lines
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, lines
}

// signalChildMain is the subprocess side of the signal tests. It prints STARTED once the app has started, and
// SHUTTING and DONE around a shutdown of the given duration, or one that never ends.
func signalChildMain(mode string) {
	con := connector.New("signal.child.application")
	con.SetOnShutdown(func(ctx context.Context) error {
		fmt.Println("SHUTTING")
		switch mode {
		case "stuck":
			<-make(chan struct{})
		case "interrupt":
			time.Sleep(3500 * time.Millisecond)
		default:
			time.Sleep(2 * time.Second)
		}
		fmt.Println("DONE")
		return nil
	})
	app := New()
	app.Add(con)
	if mode == "waitforinterrupt" {
		// The programmatic pattern: Startup, WaitForInterrupt, then Shutdown
		ctx := context.Background()
		err := app.Startup(ctx)
		if err != nil {
			os.Exit(1)
		}
		// Register the channel WaitForInterrupt uses before the parent can signal, so the first signal is not lost
		signal.Notify(app.sig, syscall.SIGINT, syscall.SIGTERM)
		fmt.Println("STARTED")
		app.WaitForInterrupt()
		app.Shutdown(ctx)
		os.Exit(0)
	}
	go func() {
		// Report the start only once Run is past its startup and waits for an interrupt
		for !con.IsStarted() {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		fmt.Println("STARTED")
		if mode == "interrupt" {
			app.Interrupt()
		}
	}()
	app.Run()
	os.Exit(0)
}

func TestApplication_RunSecondSignalExits(t *testing.T) {
	// No parallel - Handling signals
	if mode := os.Getenv("MICROBUS_TEST_SIGNAL_MODE"); mode != "" {
		signalChildMain(mode)
	}
	assert := testarossa.For(t)

	// A second signal, a while after the first, ends a shutdown that is stuck
	var firstSignal time.Time
	exitCode, lines := runSignalChild(t, "TestApplication_RunSecondSignalExits", "stuck",
		func(line string, signal func()) {
			switch line {
			case "STARTED":
				firstSignal = time.Now()
				signal()
			case "SHUTTING":
				time.Sleep(time.Until(firstSignal.Add(duplicateSignalWindow + 500*time.Millisecond)))
				signal()
			}
		},
	)
	assert.Equal(128+int(syscall.SIGTERM), exitCode, lines)
	assert.NotContains(lines, "DONE")
}

func TestApplication_RunSignalAfterInterrupt(t *testing.T) {
	// No parallel - Handling signals
	if mode := os.Getenv("MICROBUS_TEST_SIGNAL_MODE"); mode != "" {
		signalChildMain(mode)
	}
	assert := testarossa.For(t)

	// After a shutdown begun by Interrupt, the first signal does not end the process, even once the duplicate window
	// that would follow a signal in the place of the Interrupt has passed
	exitCode, lines := runSignalChild(t, "TestApplication_RunSignalAfterInterrupt", "interrupt",
		func(line string, signal func()) {
			if line == "SHUTTING" {
				time.Sleep(duplicateSignalWindow + 500*time.Millisecond)
				signal()
			}
		},
	)
	assert.Equal(0, exitCode, lines)
	assert.Contains(lines, "DONE")
}

func TestApplication_RunDuplicateSignal(t *testing.T) {
	// No parallel - Handling signals
	if mode := os.Getenv("MICROBUS_TEST_SIGNAL_MODE"); mode != "" {
		signalChildMain(mode)
	}
	assert := testarossa.For(t)

	// The same signal delivered again soon after the first was handled counts once. Sent back to back, the two would
	// merge into one pending signal before the process saw either.
	exitCode, lines := runSignalChild(t, "TestApplication_RunDuplicateSignal", "slow",
		func(line string, signal func()) {
			switch line {
			case "STARTED":
				signal()
			case "SHUTTING":
				signal()
			}
		},
	)
	assert.Equal(0, exitCode, lines)
	assert.Contains(lines, "DONE")
}

func TestApplication_WaitForInterruptDuplicateSignal(t *testing.T) {
	// No parallel - Handling signals
	if mode := os.Getenv("MICROBUS_TEST_SIGNAL_MODE"); mode != "" {
		signalChildMain(mode)
	}
	assert := testarossa.For(t)

	// A signal delivered again while the shutdown runs, as a runner that forwards a Ctrl-C does, does not end it
	exitCode, lines := runSignalChild(t, "TestApplication_WaitForInterruptDuplicateSignal", "waitforinterrupt",
		func(line string, signal func()) {
			switch line {
			case "STARTED":
				signal()
			case "SHUTTING":
				signal()
			}
		},
	)
	assert.Equal(0, exitCode, lines)
	assert.Contains(lines, "DONE")
}
