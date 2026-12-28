package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/matricateam/matrica-agent/internal/agent"
)

const (
	maxAppCommandBytes = 8192
	appCommandQueue    = 32
	appSnapshotPeriod  = 200 * time.Millisecond
)

var errAppInput = errors.New("خواندن فرمان‌های رابط Android ممکن نشد.")

type appCommand struct {
	Action     string `json:"action"`
	Key        string `json:"key"`
	URL        string `json:"url"`
	HealthPath string `json:"healthPath"`
}

type appService struct {
	Key        string `json:"key"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	URL        string `json:"url"`
	HealthPath string `json:"healthPath"`
	Message    string `json:"message"`
	Tested     bool   `json:"tested"`
	Pending    bool   `json:"pending"`
	Active     bool   `json:"active"`
}

type appSnapshot struct {
	Services []appService `json:"services"`
	Error    string       `json:"error"`
}

// runAppTunnel gives one app process a private control stream for one tunnel run.
// The stdin reader owns connection lifetime. EOF cancels probes and the tunnel
// even if command execution or a write to stdout is in progress.
func runAppTunnel(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, startTunnel func(context.Context) int) int {
	var local agent.LocalServices
	ctx, cancel := context.WithCancelCause(context.WithValue(ctx, servicesKey{}, &local))
	defer cancel(nil)

	watch := make(chan bool, 1)
	listen := make(chan struct{})
	commands := make(chan appCommand, appCommandQueue)
	go readAppCommands(ctx, stdin, watch, listen, commands, cancel)
	select {
	case <-ctx.Done():
		return 0
	case valid := <-watch:
		if !valid {
			fmt.Fprintln(stderr, "درخواست آغاز ارتباط رابط Android معتبر نیست.")
			return 2
		}
	}

	write := json.NewEncoder(stdout).Encode
	previous := appServices(&local)
	if err := write(appSnapshot{Services: previous}); err != nil {
		return 1
	}
	close(listen)

	done := make(chan int, 1)
	go func() { done <- startTunnel(ctx) }()
	results := make(chan string)
	go handleAppCommands(ctx, &local, commands, results)
	ticker := time.NewTicker(appSnapshotPeriod)
	defer ticker.Stop()

	for {
		var message string
		var commandFinished bool
		select {
		case <-ctx.Done():
			<-done
			return appExitCode(ctx, stderr, 0)
		case code := <-done:
			return appExitCode(ctx, stderr, code)
		case message = <-results:
			commandFinished = true
		case <-ticker.C:
		}
		services := appServices(&local)
		if !commandFinished && slices.Equal(services, previous) {
			continue
		}
		if err := write(appSnapshot{Services: services, Error: message}); err != nil {
			cancel(nil)
			<-done
			return 1
		}
		previous = services
	}
}

func appExitCode(ctx context.Context, stderr io.Writer, code int) int {
	if errors.Is(context.Cause(ctx), errAppInput) {
		fmt.Fprintln(stderr, errAppInput)
		return 1
	}
	return code
}

func readAppCommands(ctx context.Context, stdin io.Reader, watch chan<- bool, listen <-chan struct{}, commands chan<- appCommand, cancel context.CancelCauseFunc) {
	// The process can exit while Scan is waiting for its parent to send another
	// line. No completion path waits for this goroutine.
	input := bufio.NewScanner(stdin)
	input.Buffer(make([]byte, 4096), maxAppCommandBytes+2)
	input.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if atEOF && len(data) != 0 && !bytes.ContainsRune(data, '\n') {
			return 0, nil, errAppInput
		}
		return bufio.ScanLines(data, atEOF)
	})
	if !input.Scan() || parseAppCommand(input.Bytes()) != (appCommand{Action: "watch"}) {
		watch <- false
		return
	}
	watch <- true
	select {
	case <-ctx.Done():
		return
	case <-listen:
	}
	for input.Scan() {
		if len(input.Bytes()) > maxAppCommandBytes {
			cancel(errAppInput)
			return
		}
		command := parseAppCommand(input.Bytes())
		select {
		case <-ctx.Done():
			return
		case commands <- command:
		default:
			cancel(errAppInput)
			return
		}
	}
	if input.Err() != nil {
		cancel(errAppInput)
		return
	}
	cancel(nil)
}

func parseAppCommand(line []byte) appCommand {
	if len(line) > maxAppCommandBytes {
		return appCommand{}
	}
	var command appCommand
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&command) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return appCommand{}
	}
	return command
}

func handleAppCommands(ctx context.Context, local *agent.LocalServices, commands <-chan appCommand, results chan<- string) {
	for {
		var command appCommand
		select {
		case <-ctx.Done():
			return
		case command = <-commands:
		}
		if ctx.Err() != nil {
			return
		}
		message := applyAppCommand(ctx, local, command)
		select {
		case <-ctx.Done():
			return
		case results <- message:
		}
	}
}

func applyAppCommand(ctx context.Context, local *agent.LocalServices, command appCommand) string {
	const invalid = "فرمان سرویس معتبر نیست."
	if command.Key == "" {
		return invalid
	}
	var err error
	switch command.Action {
	case "test":
		err = local.Test(ctx, command.Key, command.URL, command.HealthPath)
	case "approve", "reject":
		if command.URL != "" || command.HealthPath != "" {
			return invalid
		}
		err = local.Decide(command.Key, command.Action == "approve")
	default:
		return invalid
	}
	// LocalServices errors are operator messages. They omit the supplied
	// address, health path, and underlying network errors.
	if err != nil {
		return err.Error()
	}
	return ""
}

func appServices(local *agent.LocalServices) []appService {
	current := local.Snapshot()
	services := make([]appService, len(current))
	for i, service := range current {
		services[i] = appService{
			Key: service.Key, ID: service.ID, Name: service.Name, Kind: service.Kind,
			URL: service.Target.URL, HealthPath: service.Target.HealthPath, Message: service.Message,
			Tested: service.Tested, Pending: service.Pending || service.Testing, Active: service.Active,
		}
	}
	return services
}
