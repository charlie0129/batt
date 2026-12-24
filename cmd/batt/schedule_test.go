package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/charlie0129/batt/pkg/calibration"
	"github.com/charlie0129/batt/pkg/client"
	"github.com/charlie0129/batt/pkg/config"
	"github.com/charlie0129/batt/pkg/utils/ptr"
)

func TestScheduleShowIsReadOnly(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "batt-schedule-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "daemon.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	var cron string
	next := time.Date(2030, 1, 6, 10, 0, 0, 0, time.Local)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("schedule show attempted to change state: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var response interface{}
		switch r.URL.Path {
		case "/config":
			response = config.RawFileConfig{Cron: ptr.To(cron)}
		case "/telemetry":
			response = client.TelemetryResponse{Calibration: &calibration.Status{ScheduledAt: next}}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	previousClient := apiClient
	apiClient = client.NewClient(socket)
	t.Cleanup(func() { apiClient = previousClient })

	const shown = "Schedule: 0 10 * * 0\nNext run: 2030-01-06 10:00:00\n"
	for _, tt := range []struct {
		name string
		args []string
		cron string
		want string
	}{
		{name: "show", args: []string{"show"}, cron: "0 10 * * 0", want: shown},
		{name: "no arguments", args: []string{}, cron: "0 10 * * 0", want: shown},
		{name: "not set", args: []string{"show"}, want: "Calibration schedule is not set.\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cron = tt.cron
			command := NewScheduleCommand()
			command.GroupID = ""
			var out bytes.Buffer
			command.SetOut(&out)
			command.SetArgs(tt.args)
			if err := command.Execute(); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}
