//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/kafeifei/xdial/core/controlpipe"
	"github.com/kafeifei/xdial/core/windowsservice"
	"golang.org/x/sys/windows/svc"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	inService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	args := os.Args[1:]
	if inService {
		dir, _, err := stateDir(args)
		if err != nil {
			return err
		}
		return windowsservice.RunService(dir)
	}
	if len(args) < 1 {
		return errors.New("usage: xdial-service serve|status|connect|switch|disconnect")
	}
	op := args[0]
	if op == "serve" {
		dir, route, err := stateDir(args[1:])
		if err != nil {
			return err
		}
		service, err := windowsservice.OpenRoute(dir, route)
		if err != nil {
			return err
		}
		stop := serviceDone()
		select {
		case <-stop:
		case <-service.ShutdownRequested():
		}
		return service.Close()
	}
	if op != "status" && op != "connect" && op != "switch" && op != "disconnect" {
		return errors.New("unknown operation")
	}
	return client(op, args[1:])
}

func stateDir(args []string) (string, string, error) {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	state := flags.String("state", "", "installer-owned service state directory")
	route := flags.String("route", "wintun", "hand-test route: wintun, wfp or windivert")
	if err := flags.Parse(args); err != nil {
		return "", "", err
	}
	if flags.NArg() != 0 || *state == "" {
		return "", "", errors.New("serve requires --state")
	}
	return *state, *route, nil
}

func serviceDone() <-chan struct{} {
	ctx, stop := signalContext()
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx.Done()
}

func client(op string, args []string) error {
	flags := flag.NewFlagSet(op, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	pipe := flags.String("pipe", "", "installer-published pipe name")
	serverSID := flags.String("server-sid", "", "installer-published service account SID")
	instance := flags.String("instance", "", "expected service instance from status")
	revision := flags.Uint64("revision", 0, "expected status revision")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *pipe == "" || *serverSID == "" {
		return errors.New("pipe name and server SID must come from the installer")
	}
	if op != "status" && *instance == "" {
		return errors.New("instance from status is required")
	}
	var payload []byte
	if op != "status" {
		mutation := windowsservice.Mutation{ExpectedInstance: *instance, ExpectedRevision: *revision}
		if op != "disconnect" {
			raw, err := io.ReadAll(io.LimitReader(os.Stdin, controlpipe.MaxFrame))
			if err != nil {
				return err
			}
			if len(raw) >= controlpipe.MaxFrame {
				return errors.New("profile exceeds control limit")
			}
			mutation.Profile = raw
		}
		var err error
		payload, err = json.Marshal(mutation)
		if err != nil {
			return errors.New("invalid profile")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := controlpipe.Dial(ctx, *pipe, *serverSID)
	if err != nil {
		return err
	}
	defer conn.Close()
	raw, err := conn.Call(ctx, op, payload)
	if err != nil {
		return err
	}
	var outcome windowsservice.Outcome
	if err = json.Unmarshal(raw, &outcome); err != nil {
		return errors.New("invalid control response")
	}
	if err = json.NewEncoder(os.Stdout).Encode(outcome); err != nil {
		return err
	}
	if outcome.Code != windowsservice.CodeOK && outcome.Code != windowsservice.CodeWaitingNetwork {
		return errors.New(outcome.Code)
	}
	return nil
}
