package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/store"
)

func TestChangedFieldNamesComparesByContent(t *testing.T) {
	one, other := 1.0, 1.0
	got := changedFieldNames([]auditField{
		{"same pointer value", &one, &other},
		{"config spacing", json.RawMessage(`{"host": "a"}`), json.RawMessage(`{"host":"a"}`)},
		{"config value", json.RawMessage(`{"host":"a"}`), json.RawMessage(`{"host":"b"}`)},
		{"nil and empty pointer", (*float64)(nil), &one},
		{"slice order", []int{1, 2}, []int{2, 1}},
		{"same slice", []string{"a"}, []string{"a"}},
	})
	want := []string{"config value", "nil and empty pointer", "slice order"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("changed = %v, want %v", got, want)
	}
	if got := withoutField([]string{"enabled", "name"}, "enabled"); !reflect.DeepEqual(got, []string{"name"}) {
		t.Fatalf("withoutField = %v", got)
	}
}

// Every configuration change leaves an entry naming who did it and what it
// touched; an edit lists the fields that changed and never their content.
func TestConfigurationChangesAreAuditedIntegration(t *testing.T) {
	f := newUsersFixture(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	const secret = "secret-body-must-not-reach-the-audit-log"

	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		rec := f.do(method, path, body)
		if rec.Code != want {
			t.Fatalf("%s %s = %d, body=%s", method, path, rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	entry := func(action, target string) map[string]any {
		t.Helper()
		e := f.auditFor(action, target)
		if e == nil {
			t.Fatalf("no %s entry for %s", action, target)
		}
		if e.Actor != f.admin.ID {
			t.Errorf("%s actor = %q, want %q", action, e.Actor, f.admin.ID)
		}
		if strings.Contains(string(e.Detail), secret) {
			t.Errorf("%s detail carries a body or note: %s", action, e.Detail)
		}
		return f.auditDetail(e, action)
	}
	count := func(action, target string) int {
		t.Helper()
		entries, _, err := f.store.ListAudit(ctx, store.AuditFilter{Action: action, Target: target, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range entries {
			if e.Action == action {
				n++
			}
		}
		return n
	}
	changed := func(d map[string]any) []string {
		raw, _ := d["changed"].([]any)
		out := make([]string, 0, len(raw))
		for _, v := range raw {
			out = append(out, v.(string))
		}
		return out
	}

	// Clients, sites and departments.
	client := call(http.MethodPost, "/api/clients", `{"name":"Acme `+suffix+`"}`, http.StatusCreated)
	clientID := client["id"].(string)
	if d := entry("client.create", clientID); d["name"] != "Acme "+suffix {
		t.Errorf("client.create detail = %v", d)
	}
	call(http.MethodPatch, "/api/clients/"+clientID, `{"name":"Acme Ltd `+suffix+`"}`, http.StatusOK)
	if d := entry("client.update", clientID); d["name"] != "Acme Ltd "+suffix || d["previous_name"] != "Acme "+suffix {
		t.Errorf("client.update detail = %v", d)
	}
	site := call(http.MethodPost, "/api/sites", `{"client_id":"`+clientID+`","name":"HQ `+suffix+`"}`, http.StatusCreated)
	siteID := site["id"].(string)
	if d := entry("site.create", siteID); d["name"] != "HQ "+suffix || d["client_id"] != clientID {
		t.Errorf("site.create detail = %v", d)
	}
	call(http.MethodPatch, "/api/sites/"+siteID, `{"name":"Head office `+suffix+`"}`, http.StatusOK)
	if d := entry("site.update", siteID); d["previous_name"] != "HQ "+suffix {
		t.Errorf("site.update detail = %v", d)
	}
	group := call(http.MethodPost, "/api/groups", `{"name":"Finance `+suffix+`","site_id":"`+siteID+`"}`, http.StatusCreated)
	if d := entry("group.create", group["id"].(string)); d["name"] != "Finance "+suffix || d["site_id"] != siteID {
		t.Errorf("group.create detail = %v", d)
	}

	// A device's description and note: which changed, never the text.
	agent, err := f.store.CreateAgent(ctx, "AUDIT-"+suffix, "linux", "amd64", "0.14.0", "tok-"+suffix, &siteID, nil)
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPatch, "/api/devices/"+agent.ID, `{"description":"","note":"`+secret+`"}`, http.StatusOK)
	if d := entry("device.update", agent.ID); d["hostname"] != agent.Hostname || !reflect.DeepEqual(changed(d), []string{"note"}) {
		t.Errorf("device.update detail = %v", d)
	}
	call(http.MethodPatch, "/api/devices/"+agent.ID, `{"description":"","note":"`+secret+`"}`, http.StatusOK)
	if n := count("device.update", agent.ID); n != 1 {
		t.Errorf("saving the same description and note again wrote %d device.update entries, want 1", n)
	}

	// A policy, and a check and a task on it.
	policy := call(http.MethodPost, "/api/policies", `{"name":"Baseline `+suffix+`"}`, http.StatusCreated)
	policyID := policy["id"].(string)
	if d := entry("policy.create", policyID); d["name"] != "Baseline "+suffix {
		t.Errorf("policy.create detail = %v", d)
	}
	checkBody := func(interval int, spacing string) string {
		return `{"type":"ping","name":"Gateway ` + suffix + `","policy_id":"` + policyID + `","config":{"host":` + spacing + `"10.0.0.1"},"interval_sec":` + strconv.Itoa(interval) + `,"enabled":true}`
	}
	check := call(http.MethodPost, "/api/checks", checkBody(60, ""), http.StatusCreated)
	checkID := check["id"].(string)
	if d := entry("check.create", checkID); d["name"] != "Gateway "+suffix || d["type"] != "ping" || d["policy_id"] != policyID || d["targets"] != float64(1) {
		t.Errorf("check.create detail = %v", d)
	}
	call(http.MethodPut, "/api/checks/"+checkID, checkBody(120, " "), http.StatusOK)
	if d := entry("check.update", checkID); !reflect.DeepEqual(changed(d), []string{"interval_sec"}) {
		t.Errorf("check.update changed = %v, want only interval_sec (the settings were only respaced)", changed(d))
	}
	call(http.MethodPut, "/api/checks/"+checkID, checkBody(120, ""), http.StatusOK)
	if n := count("check.update", checkID); n != 1 {
		t.Errorf("an edit that changed nothing wrote a check.update entry (%d)", n)
	}
	call(http.MethodDelete, "/api/checks/"+checkID, "", http.StatusOK)
	if d := entry("check.delete", checkID); d["name"] != "Gateway "+suffix {
		t.Errorf("check.delete detail = %v", d)
	}

	taskBody := func(script string) string {
		return `{"name":"Cleanup ` + suffix + `","shell":"bash","script":"echo ` + script + `","schedule_kind":"interval","interval_sec":3600,"enabled":true,"policy_id":"` + policyID + `"}`
	}
	task := call(http.MethodPost, "/api/tasks", taskBody("one"), http.StatusCreated)
	taskID := task["id"].(string)
	if d := entry("task.create", taskID); d["name"] != "Cleanup "+suffix || d["schedule_kind"] != "interval" || d["policy_id"] != policyID {
		t.Errorf("task.create detail = %v", d)
	}
	call(http.MethodPut, "/api/tasks/"+taskID, taskBody(secret), http.StatusOK)
	if d := entry("task.update", taskID); !reflect.DeepEqual(changed(d), []string{"script"}) {
		t.Errorf("task.update changed = %v, want [script]", changed(d))
	}
	call(http.MethodDelete, "/api/tasks/"+taskID, "", http.StatusOK)
	if d := entry("task.delete", taskID); d["name"] != "Cleanup "+suffix {
		t.Errorf("task.delete detail = %v", d)
	}
	call(http.MethodDelete, "/api/policies/"+policyID, "", http.StatusOK)
	if d := entry("policy.delete", policyID); d["name"] != "Baseline "+suffix {
		t.Errorf("policy.delete detail = %v", d)
	}

	// A library script.
	script := call(http.MethodPost, "/api/scripts", `{"name":"Disk report `+suffix+`","shell":"bash","body":"df -h"}`, http.StatusCreated)
	scriptID := script["id"].(string)
	if d := entry("script.create", scriptID); d["name"] != "Disk report "+suffix || d["shell"] != "bash" {
		t.Errorf("script.create detail = %v", d)
	}
	call(http.MethodPut, "/api/scripts/"+scriptID, `{"name":"Disk report `+suffix+`","shell":"bash","body":"`+secret+`"}`, http.StatusOK)
	if d := entry("script.update", scriptID); !reflect.DeepEqual(changed(d), []string{"body"}) {
		t.Errorf("script.update changed = %v, want [body]", changed(d))
	}
	call(http.MethodDelete, "/api/scripts/"+scriptID, "", http.StatusOK)
	if d := entry("script.delete", scriptID); d["name"] != "Disk report "+suffix {
		t.Errorf("script.delete detail = %v", d)
	}
	// Deleting what does not exist changes nothing and records nothing.
	missing := uuid.NewString()
	call(http.MethodDelete, "/api/scripts/"+missing, "", http.StatusNotFound)
	call(http.MethodDelete, "/api/clients/"+missing, "", http.StatusNotFound)
	if n := count("script.delete", missing) + count("client.delete", missing); n != 0 {
		t.Errorf("deleting unknown objects wrote %d audit entries", n)
	}

	// Removing the site and the client keeps their names in the trail.
	if err := f.store.DeleteAgent(ctx, agent.ID); err != nil {
		t.Fatal(err)
	}
	call(http.MethodDelete, "/api/sites/"+siteID, "", http.StatusOK)
	if d := entry("site.delete", siteID); d["name"] != "Head office "+suffix {
		t.Errorf("site.delete detail = %v", d)
	}
	call(http.MethodDelete, "/api/clients/"+clientID, "", http.StatusOK)
	if d := entry("client.delete", clientID); d["name"] != "Acme Ltd "+suffix {
		t.Errorf("client.delete detail = %v", d)
	}
}
