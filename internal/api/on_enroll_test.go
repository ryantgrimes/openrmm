package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/ai"
	"github.com/p1ngu/rmm/internal/auth"
	"github.com/p1ngu/rmm/internal/config"
	"github.com/p1ngu/rmm/internal/hub"
	"github.com/p1ngu/rmm/internal/jobs"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/remote"
	"github.com/p1ngu/rmm/internal/store"
)

// CI-only PostgreSQL test through the real router. devices.on_enroll is off
// unless an administrator turns it on; an on-enrollment task attached to a
// macOS-targeted policy makes a Mac that enrols under it get one pre-approved
// job for the task's script, a Windows agent gets nothing, and the switch
// itself is audited as its own entry.
func TestOnEnrollTasksE2E(t *testing.T) {
	url := os.Getenv("RMM_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("RMM_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	st := newTestStore(t, url)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	h := hub.New()
	cfg := &config.Config{APIRateLimit: 100000, SettingsEncryptionKey: "synthetic-on-enroll-key"}
	chat := ai.NewEngine(ai.NewClient("", "", ""), st, nil, nil, cfg)
	srv := New(cfg, st, h, jobs.New(st, h).WithSettings(cfg), remote.NewManager(st, h, "", "", "", false, false), remote.NewRelay(), chat, nil, nil)
	handler := srv.Router()
	u, err := st.CreateUserWithScopes(ctx, "admin-"+uuid.NewString(), "hash", models.RoleAdmin, nil)
	must(err)
	token := auth.NewToken()
	must(st.CreateSession(ctx, u.ID, auth.Hash(token), time.Now().Add(time.Hour)))
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, strings.NewReader(string(b)))
		req.RemoteAddr = "198.51.100.43:1234"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	setting := func() bool {
		t.Helper()
		rec := call("GET", "/api/config", nil)
		var out struct {
			Devices struct {
				OnEnroll bool `json:"on_enroll"`
			} `json:"devices"`
		}
		must(json.Unmarshal(rec.Body.Bytes(), &out))
		return out.Devices.OnEnroll
	}
	jobsFor := func(agentID string) []models.Job {
		t.Helper()
		js, err := st.ListJobs(ctx, agentID, 20)
		must(err)
		return js
	}

	if setting() {
		t.Fatal("devices.on_enroll defaults to on; it must start off")
	}

	// A macOS-targeted policy carries its on-enrollment task to new Macs only.
	pol, err := st.CreatePolicy(ctx, "New Mac bootstrap", "", "")
	must(err)
	if _, err := st.AssignPolicy(ctx, pol.ID, models.ScopeGlobal, models.GlobalScopeID, models.TargetOSMacOS, ""); err != nil {
		t.Fatal(err)
	}
	_, err = st.CreateTask(ctx, &models.Task{
		Name:         "Install Homebrew",
		Shell:        models.ShellBash,
		Script:       "#!/bin/bash" + "\n" + "exec curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh",
		ScheduleKind: models.ScheduleOnEnroll,
		TimeoutSec:   3600,
		Enabled:      true,
		Attachments:  []models.Attachment{{PolicyID: &pol.ID}},
	})
	must(err)
	suffix := uuid.NewString()[:8]
	mac, err := st.CreateAgent(ctx, "mac-"+suffix, "darwin", "arm64", "0.14.0", "hash-"+uuid.NewString(), nil, nil)
	must(err)
	win, err := st.CreateAgent(ctx, "win-"+suffix, "windows", "amd64", "0.14.0", "hash-"+uuid.NewString(), nil, nil)
	must(err)

	// Off: an enrolling Mac is left as it is.
	srv.onEnrollTasks(ctx, mac.ID)
	if js := jobsFor(mac.ID); len(js) != 0 {
		t.Fatalf("jobs with the option off = %d, want 0", len(js))
	}

	if rec := call("PUT", "/api/config", map[string]any{"devices": map[string]any{"on_enroll": true}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT devices.on_enroll=true = %d: %s", rec.Code, rec.Body.String())
	}
	if !setting() {
		t.Fatal("devices.on_enroll did not stick")
	}

	// On: a Mac that enrols under the policy gets the task's job, pre-approved,
	// with the task's own timeout.
	srv.onEnrollTasks(ctx, mac.ID)
	js := jobsFor(mac.ID)
	if len(js) != 1 {
		t.Fatalf("jobs after a Mac enrols with the option on = %d, want 1", len(js))
	}
	if js[0].Shell != models.ShellBash {
		t.Fatalf("job shell = %q, want %q", js[0].Shell, models.ShellBash)
	}
	// The whole point of an enrollment default: the Mac gets the task without a
	// person approving a job first.
	if js[0].RequiresApproval {
		t.Fatal("the enrollment job waits for approval; the option promises it does not")
	}
	if js[0].TimeoutSec != 3600 {
		t.Fatalf("timeout = %d, want the task's 3600", js[0].TimeoutSec)
	}

	// A Windows agent enrolling under the same option gets nothing: the policy
	// targets macOS only.
	srv.onEnrollTasks(ctx, win.ID)
	if js := jobsFor(win.ID); len(js) != 0 {
		t.Fatalf("Windows jobs = %d, want 0", len(js))
	}

	// The switch is audited as its own entry, and each job the enrollment
	// creates as its own.
	entries, _, err := st.ListAudit(ctx, store.AuditFilter{Action: "config.on_enroll", Limit: 5})
	must(err)
	if len(entries) == 0 {
		t.Fatal("no config.on_enroll audit entry for the save that turned it on")
	}
	created, _, err := st.ListAudit(ctx, store.AuditFilter{Action: "device.on_enroll", Limit: 5})
	must(err)
	if len(created) != 1 {
		t.Fatalf("device.on_enroll audit entries = %d, want 1", len(created))
	}
}
