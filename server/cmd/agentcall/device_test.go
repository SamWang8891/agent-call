package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"rsc.io/qr"

	"github.com/SamWang8891/agent-call/server/internal/model"
)

func TestRenderQR(t *testing.T) {
	const text = "agentcall://pair?server=https%3A%2F%2Fagentcall.example.com&code=K7QF-3MZD"
	var b bytes.Buffer
	if err := renderQR(&b, text); err != nil {
		t.Fatal(err)
	}
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		t.Fatal(err)
	}
	size := code.Size + 2*qrQuietZone
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	if len(lines) != (size+1)/2 {
		t.Fatalf("%d lines, want %d", len(lines), (size+1)/2)
	}
	want := func(x, y int) bool {
		x, y = x-qrQuietZone, y-qrQuietZone
		return x >= 0 && y >= 0 && x < code.Size && y < code.Size && code.Black(x, y)
	}
	for i, line := range lines {
		if !strings.HasPrefix(line, qrColors) || !strings.HasSuffix(line, qrReset) {
			t.Fatalf("line %d lacks the explicit colors: %q", i, line)
		}
		cells := []rune(strings.TrimSuffix(strings.TrimPrefix(line, qrColors), qrReset))
		if len(cells) != size {
			t.Fatalf("line %d has %d cells, want %d", i, len(cells), size)
		}
		for x, c := range cells {
			// The foreground is black: a drawn half is a dark module.
			top, bottom := c == '█' || c == '▀', c == '█' || c == '▄'
			if top != want(x, 2*i) || bottom != want(x, 2*i+1) {
				t.Fatalf("cell (%d, line %d) = %q, want top %v bottom %v", x, i, c, want(x, 2*i), want(x, 2*i+1))
			}
		}
	}
	// The quiet zone is light on every side.
	if strings.ContainsAny(string([]rune(strings.TrimPrefix(lines[0], qrColors))[:size]), "█▀▄") {
		t.Error("top quiet zone has dark modules")
	}
}

// deviceAPI is a fake server for agentcall device.
type deviceAPI struct {
	mu      sync.Mutex
	devices []model.Device
	deleted []string
	lists   int
	onList  func(n int) // called with the list count
}

func (a *deviceAPI) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rk_t" {
			w.WriteHeader(401)
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/devices":
			a.lists++
			if a.onList != nil {
				a.onList(a.lists)
			}
			_ = json.NewEncoder(w).Encode(model.DeviceList{Devices: a.devices})
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/devices/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/devices/")
			a.deleted = append(a.deleted, id)
			w.WriteHeader(204)
		case r.Method == "POST" && r.URL.Path == "/v1/devices/pair-codes":
			var req model.PairCodeRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Name == "taken" {
				w.WriteHeader(409)
				_, _ = io.WriteString(w, `{"error":{"code":"name_taken","message":"a device is called taken"}}`)
				return
			}
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(model.PairCodeResponse{Code: "K7QF-3MZD", Name: req.Name,
				ExpiresAt: time.Now().Add(10 * time.Minute), PairURL: "agentcall://pair?server=x&code=K7QF-3MZD"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runDeviceCmd(t *testing.T, srv *httptest.Server, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code := deviceMain(ctx, append(args, "--server", srv.URL, "--api-key", "rk_t"), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestDeviceList(t *testing.T) {
	seen := time.Date(2026, 11, 30, 9, 30, 0, 0, time.UTC)
	a := &deviceAPI{devices: []model.Device{
		{ID: "d_01AAA", Name: "sam-iphone", Platform: "ios", APNsEnv: "sandbox", TokenPrefix: model.Ptr("ab12cd34"), AppVersion: model.Ptr("1.0"), LastSeenAt: &seen, Busy: true},
		{ID: "d_01BBB", Name: "old-phone", Platform: "ios"},
	}}
	srv := a.server(t)
	code, out, _ := runDeviceCmd(t, srv, "list")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "NAME") || !strings.Contains(lines[1], "sam-iphone") ||
		!strings.Contains(lines[1], "ab12cd34") || !strings.HasSuffix(lines[1], "yes") || !strings.Contains(lines[2], "old-phone") {
		t.Errorf("table:\n%s", out)
	}
	code, out, _ = runDeviceCmd(t, srv, "list", "--json")
	var dl model.DeviceList
	if code != 0 || json.Unmarshal([]byte(out), &dl) != nil || len(dl.Devices) != 2 {
		t.Errorf("json: %d %s", code, out)
	}
}

func TestDeviceRemove(t *testing.T) {
	a := &deviceAPI{devices: []model.Device{{ID: "d_01AAA", Name: "sam-iphone"}}}
	srv := a.server(t)
	if code, out, _ := runDeviceCmd(t, srv, "rm", "sam-iphone"); code != 0 || !strings.Contains(out, "sam-iphone (d_01AAA)") {
		t.Errorf("rm by name: %d %s", code, out)
	}
	if code, _, _ := runDeviceCmd(t, srv, "rm", "d_01ZZZ"); code != 0 {
		t.Errorf("rm by id: %d", code)
	}
	if code, _, errOut := runDeviceCmd(t, srv, "rm", "nobody"); code != 1 || !strings.Contains(errOut, "no device named") {
		t.Errorf("rm unknown: %d %s", code, errOut)
	}
	if strings.Join(a.deleted, ",") != "d_01AAA,d_01ZZZ" {
		t.Errorf("deleted %v", a.deleted)
	}
	if code, _, _ := runDeviceCmd(t, srv, "rm"); code != 64 {
		t.Errorf("rm without arg: %d", code)
	}
}

func TestDevicePair(t *testing.T) {
	old := pairPollEvery
	pairPollEvery = 20 * time.Millisecond
	t.Cleanup(func() { pairPollEvery = old })

	a := &deviceAPI{devices: []model.Device{{ID: "d_01OLD", Name: "sam-iphone"}}}
	// The phone pairs between the second and third list.
	a.onList = func(n int) {
		if n == 3 {
			a.devices = append(a.devices, model.Device{ID: "d_01NEW", Name: "sam-iphone"})
		}
	}
	srv := a.server(t)
	code, out, errOut := runDeviceCmd(t, srv, "pair", "--name", "sam-iphone")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	for _, want := range []string{"\x1b[38;5;16;48;5;231m", "Code:     K7QF-3MZD", "URL:      agentcall://pair?server=x&code=K7QF-3MZD", "Expires:", "Paired sam-iphone (d_01NEW)"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}

	if code, out, _ := runDeviceCmd(t, srv, "pair", "--name", "x", "--no-wait"); code != 0 || strings.Contains(out, "Paired") {
		t.Errorf("--no-wait: %d %s", code, out)
	}
	if code, _, errOut := runDeviceCmd(t, srv, "pair", "--name", "taken"); code != 1 || !strings.Contains(errOut, "name_taken") {
		t.Errorf("taken: %d %s", code, errOut)
	}
	if code, _, _ := runDeviceCmd(t, srv, "pair"); code != 64 {
		t.Errorf("no name: %d", code)
	}
	if code, _, _ := runDeviceCmd(t, srv, "frobnicate"); code != 64 {
		t.Errorf("unknown subcommand: %d", code)
	}
}
