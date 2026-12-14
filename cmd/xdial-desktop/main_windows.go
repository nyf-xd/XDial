//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kafeifei/xdial/core/windowsdesktop"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("xdial-desktop", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	pipe := flags.String("pipe", "", "installer-published control pipe name")
	sid := flags.String("server-sid", "", "installer-published service account SID")
	dirFlag := flags.String("configuration", "", "user configuration directory")
	route := flags.String("route", "wintun", "hand-test route: wintun, wfp or windivert")
	if err := flags.Parse(args); err != nil {
		return err
	}
	dir, err := configurationDir(*dirFlag)
	if err != nil {
		return err
	}
	command := "ui"
	rest := flags.Args()
	if len(rest) > 0 {
		command = rest[0]
		rest = rest[1:]
	}
	switch *route {
	case "wintun", "wfp", "windivert":
	default:
		return fmt.Errorf("unknown route")
	}
	if command != "ui" && command != "status" && command != "connect" && command != "disconnect" && command != "switch" && command != "import" && command != "stop" {
		return fmt.Errorf("unknown command")
	}
	var managed *managedService
	var endpoint windowsdesktop.Endpoint
	if *pipe == "" && *sid == "" {
		// Hand-test mode without an installer: a private state directory plus
		// an elevated service started on demand through a normal UAC consent.
		var err error
		if managed, err = resolveManaged(*route); err != nil {
			return err
		}
		endpoint = managed.Endpoint()
	} else if *pipe == "" || *sid == "" {
		return fmt.Errorf("pipe name and server SID must come from the installer")
	} else {
		endpoint = windowsdesktop.Endpoint{Pipe: *pipe, ServerSID: *sid}
	}
	switch command {
	case "ui":
		if len(rest) != 0 {
			return fmt.Errorf("unexpected argument")
		}
		return runUI(dir, endpoint, managed, *route)
	case "status", "connect", "disconnect":
		if len(rest) != 0 {
			return fmt.Errorf("unexpected argument")
		}
		return runCommand(dir, endpoint, managed, command, "")
	case "stop":
		if len(rest) != 0 {
			return fmt.Errorf("unexpected argument")
		}
		if managed == nil {
			return fmt.Errorf("stop is only available in managed mode")
		}
		ctx, cancel := context.WithTimeout(context.Background(), windowsdesktop.CallBudget())
		defer cancel()
		return managed.Shutdown(ctx)
	case "switch":
		inner := flag.NewFlagSet("switch", flag.ContinueOnError)
		scene := inner.String("scenario", "", "scenario id")
		if err = inner.Parse(rest); err != nil {
			return err
		}
		if inner.NArg() != 0 || *scene == "" {
			return fmt.Errorf("switch requires --scenario")
		}
		return runCommand(dir, endpoint, managed, command, *scene)
	case "import":
		inner := flag.NewFlagSet("import", flag.ContinueOnError)
		name := inner.String("name", "", "source name")
		if err = inner.Parse(rest); err != nil {
			return err
		}
		if inner.NArg() != 1 {
			return fmt.Errorf("import requires a file")
		}
		return runImport(dir, endpoint, inner.Arg(0), *name)
	default:
		return fmt.Errorf("unknown command")
	}
}

func configurationDir(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	home, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "XDial", "configuration"), nil
}

func openController(dir string, endpoint windowsdesktop.Endpoint) (*windowsdesktop.Controller, error) {
	store, err := windowsdesktop.LoadOrCreate(dir, windowsdesktop.DPAPIKeys{Dir: dir})
	if err != nil {
		return nil, err
	}
	return windowsdesktop.New(store, endpoint), nil
}

func runCommand(dir string, endpoint windowsdesktop.Endpoint, managed *managedService, command, scenario string) error {
	controller, err := openController(dir, endpoint)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if managed != nil && managed.route != "wintun" && command == "connect" {
		fmt.Println("vpn_backend_unavailable")
		if text := windowsdesktop.Explain("vpn_backend_unavailable"); text != "" {
			fmt.Println(text)
		}
		return fmt.Errorf("vpn_backend_unavailable")
	}
	if managed != nil && managed.route == "wintun" && (command == "connect" || command == "switch") {
		if err = managed.Ensure(ctx, nil); err != nil {
			return err
		}
	}
	var view windowsdesktop.View
	switch command {
	case "status":
		view = controller.Snapshot(ctx)
	case "connect":
		view, err = controller.Connect(ctx)
	case "disconnect":
		view, err = controller.Disconnect(ctx)
	case "switch":
		view, err = controller.SelectScenario(ctx, scenario)
	}
	printView(view)
	return err
}

func runImport(dir string, endpoint windowsdesktop.Endpoint, path, name string) error {
	raw, err := windowsdesktop.ReadUserFile(path)
	if err != nil {
		return err
	}
	if name == "" {
		name = filepath.Base(path)
	}
	controller, err := openController(dir, endpoint)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), windowsdesktop.CallBudget())
	defer cancel()
	view, err := controller.Import(ctx, string(raw), name)
	printView(view)
	return err
}

func printView(view windowsdesktop.View) {
	fmt.Println(view.StatusText())
	if text := view.IngressText(); text != "" {
		fmt.Println(text)
	}
	if view.Code != "" && view.Code != "ok" {
		fmt.Println(view.Code)
		if text := windowsdesktop.Explain(view.Code); text != "" && text != view.IngressText() {
			fmt.Println(text)
		}
	}
}
