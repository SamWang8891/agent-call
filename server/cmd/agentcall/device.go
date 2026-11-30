package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/model"
)

func init() {
	register("device", "Manage phones: agentcall device pair --name sam-iphone | list | rm <id-or-name>", runDevice)
}

const deviceUsage = `usage:
  agentcall device pair --name <name> [--no-wait]   show a pairing QR code for the app
  agentcall device list [--json]                     list paired devices
  agentcall device rm <id-or-name>                   remove a device
Every subcommand takes --server and --api-key (default $AGENTCALL_URL, $AGENTCALL_API_KEY).`

// pairPollEvery is how often device pair checks whether the phone paired.
var pairPollEvery = 2 * time.Second

func runDevice(args []string) int {
	ctx, stop := signalContext()
	defer stop()
	return deviceMain(ctx, args, os.Stdout, os.Stderr)
}

func deviceMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, deviceUsage)
		return 64
	}
	switch args[0] {
	case "pair":
		return devicePair(ctx, args[1:], stdout, stderr)
	case "list", "ls":
		return deviceList(ctx, args[1:], stdout, stderr)
	case "rm", "remove":
		return deviceRemove(ctx, args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stderr, deviceUsage)
		return 0
	}
	fmt.Fprintf(stderr, "unknown device subcommand %q\n\n%s\n", args[0], deviceUsage)
	return 64
}

// parseInterspersed parses flags that may come before or after positional
// arguments and returns the positional ones.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func devicePair(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("device pair", flag.ContinueOnError)
	fs.SetOutput(stderr)
	api := addAPIFlags(fs)
	name := fs.String("name", "", "device name, e.g. sam-iphone (lowercase letters, digits, dashes)")
	noWait := fs.Bool("no-wait", false, "exit after printing the code instead of waiting for the phone")
	qrPNG := fs.String("qr-png", "", "also write the QR code as a PNG to this path (handy to show on a screen)")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 64
	}
	if *name == "" && len(pos) == 1 {
		*name = pos[0]
	} else if len(pos) > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q\n", pos[0])
		return 64
	}
	if *name == "" {
		fmt.Fprintln(stderr, "--name is required")
		return 64
	}
	cl, err := api.client()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 64
	}
	known := map[string]bool{}
	if devs, err := cl.ListDevices(ctx); err == nil {
		for _, d := range devs {
			known[d.ID] = true
		}
	}
	pc, err := cl.CreatePairCode(ctx, *name)
	if err != nil {
		fmt.Fprintln(stderr, "agentcall device pair:", err)
		return 1
	}
	fmt.Fprintln(stdout, "Scan this with the iPhone camera (or in the agentcall app):")
	fmt.Fprintln(stdout)
	if err := renderQR(stdout, pc.PairURL); err != nil {
		fmt.Fprintln(stderr, "cannot draw the QR code:", err)
	}
	fmt.Fprintln(stdout)
	if *qrPNG != "" {
		if err := writeQRPNG(*qrPNG, pc.PairURL); err != nil {
			fmt.Fprintln(stderr, "cannot write the QR PNG:", err)
		} else {
			fmt.Fprintf(stdout, "QR PNG:   %s\n", *qrPNG)
		}
	}
	fmt.Fprintf(stdout, "Code:     %s\n", pc.Code)
	fmt.Fprintf(stdout, "Name:     %s\n", pc.Name)
	fmt.Fprintf(stdout, "URL:      %s\n", pc.PairURL)
	fmt.Fprintf(stdout, "Expires:  %s (in %s)\n", pc.ExpiresAt.Local().Format("2006-01-02 15:04:05"), time.Until(pc.ExpiresAt).Round(time.Second))
	if *noWait {
		return 0
	}

	fmt.Fprintf(stderr, "\nWaiting for %s to pair (Ctrl-C to stop)…\n", pc.Name)
	wctx, cancel := context.WithDeadline(ctx, pc.ExpiresAt.Add(5*time.Second))
	defer cancel()
	t := time.NewTicker(pairPollEvery)
	defer t.Stop()
	for {
		select {
		case <-wctx.Done():
			if ctx.Err() != nil {
				return 1
			}
			fmt.Fprintln(stderr, "The code expired; run agentcall device pair again.")
			return 1
		case <-t.C:
		}
		devs, err := cl.ListDevices(wctx)
		if err != nil {
			continue
		}
		for _, d := range devs {
			if d.Name == pc.Name && !known[d.ID] {
				fmt.Fprintf(stdout, "Paired %s (%s).\n", d.Name, d.ID)
				return 0
			}
		}
	}
}

func deviceList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("device list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	api := addAPIFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 64
	}
	cl, err := api.client()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 64
	}
	devs, err := cl.ListDevices(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "agentcall device list:", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(model.DeviceList{Devices: devs})
		return 0
	}
	if len(devs) == 0 {
		fmt.Fprintln(stderr, "No devices. Pair one with: agentcall device pair --name <name>")
		return 0
	}
	printDevices(stdout, devs)
	return 0
}

func printDevices(w io.Writer, devs []model.Device) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tID\tPLATFORM\tENV\tAPP\tTOKEN\tLAST SEEN\tBUSY")
	for _, d := range devs {
		busy := "no"
		if d.Busy {
			busy = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d.Name, d.ID, orDash(d.Platform), orDash(d.APNsEnv),
			orDash(deref(d.AppVersion)), orDash(deref(d.TokenPrefix)), timeOrDash(d.LastSeenAt), busy)
	}
	_ = tw.Flush()
}

func deviceRemove(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("device rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	api := addAPIFlags(fs)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 64
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "usage: agentcall device rm <id-or-name>")
		return 64
	}
	cl, err := api.client()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 64
	}
	target, label := pos[0], pos[0]
	// Names never contain "_", so "d_…" is always an id.
	if !strings.HasPrefix(target, "d_") {
		devs, err := cl.ListDevices(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "agentcall device rm:", err)
			return 1
		}
		target = ""
		for _, d := range devs {
			if d.Name == pos[0] {
				target, label = d.ID, fmt.Sprintf("%s (%s)", d.Name, d.ID)
				break
			}
		}
		if target == "" {
			fmt.Fprintf(stderr, "no device named %q\n", pos[0])
			return 1
		}
	}
	if err := cl.DeleteDevice(ctx, target); err != nil {
		fmt.Fprintln(stderr, "agentcall device rm:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Removed %s.\n", label)
	return 0
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func timeOrDash(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}
