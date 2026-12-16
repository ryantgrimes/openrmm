package api

import (
	"context"
	"encoding/json"
	"log"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/settings"
)

// onEnrollTasks is the enrollment default (devices.on_enroll): when the
// switch is on, every enabled task whose schedule_kind is on_enroll and that
// reaches the new device creates one pre-approved job on it. Tasks reach a
// device the same way any other task does: a direct attachment, or a
// switched-on policy whose assignment reaches the device and does not exclude
// it — which is how a macOS-targeted policy carries its on-enrollment tasks to
// new Macs and a Windows-targeted one to new Windows machines.
//
// It runs on the enrollment handshake only, never on a re-authentication. The
// jobs are created before the agent attaches, so they are waiting in the queue
// when DispatchPending runs on connect; a failure here is logged, never a
// reason to refuse the enrollment.
func (s *Server) onEnrollTasks(ctx context.Context, agentID string) {
	a, err := s.store.GetAgent(ctx, agentID)
	if err != nil || a == nil {
		return
	}
	eff, err := settings.Effective(ctx, s.store, s.cfg)
	if err != nil {
		log.Printf("enroll: devices.on_enroll unreadable agent=%s: %v", agentID, err)
		return
	}
	if !eff.DevicesOnEnroll {
		return
	}
	tasks, err := s.store.TasksForAgent(ctx, agentID, nil, nil)
	if err != nil {
		log.Printf("enroll: on-enrollment tasks unreadable agent=%s: %v", agentID, err)
		return
	}
	for i := range tasks {
		t := &tasks[i]
		if t.ScheduleKind != models.ScheduleOnEnroll {
			continue
		}
		// As on the scheduler: a task that names a library script runs its
		// body; the script's shell wins.
		var library *models.Script
		shell, script := t.Shell, t.Script
		if t.ScriptID != nil {
			sc, err := s.store.GetScript(ctx, *t.ScriptID)
			if err != nil {
				log.Printf("enroll: on-enrollment task %s script unreadable agent=%s: %v", t.ID, agentID, err)
				continue
			}
			library = sc
			shell, script = sc.Shell, sc.Body
		}
		job, err := s.jobs.RunAutomatedWithTimeout(ctx, agentID, shell, script, "task: "+t.Name, &t.ID, t.TimeoutSec, library)
		if err != nil {
			log.Printf("enroll: on-enrollment job not created task=%s agent=%s: %v", t.ID, agentID, err)
			continue
		}
		detail, _ := json.Marshal(map[string]any{"job": job.ID, "task": t.ID, "agent": agentID, "hostname": a.Hostname, "os": a.OS})
		_ = s.store.AddAudit(ctx, "system", "device.on_enroll", agentID, detail)
	}
}
