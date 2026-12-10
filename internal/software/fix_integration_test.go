package software

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/p1ngu/rmm/internal/hub"
	"github.com/p1ngu/rmm/internal/jobs"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store"
)

func newSoftwareTestStore(t *testing.T, databaseURL string) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	schema := "software_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE")
		admin.Close()
	})
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	st, err := store.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return st, db
}

// An approved PowerShell update that fails because winget will not cross
// install technologies is fixed by the server on its own, once: the fix job
// runs without approval, the update shows it is being fixed, and the fix's
// result is the update's result.
func TestInstallTypeFixIntegration(t *testing.T) {
	databaseURL := os.Getenv("RMM_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RMM_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, db := newSoftwareTestStore(t, databaseURL)
	agent, err := st.CreateAgent(ctx, "fix-agent", "windows", "amd64", "1.0.0", "token-fix", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceDevicePackages(ctx, agent.ID, "windows", []store.DevicePackage{
		{Manager: "winget", PackageID: "Microsoft.PowerShell", Name: "PowerShell 7-x64", InstalledVersion: "7.6.11.0", AvailableVersion: "7.7.1.0"},
		{Manager: "winget", PackageID: "Google.Chrome", Name: "Google Chrome", InstalledVersion: "1.0", AvailableVersion: "2.0"},
	}); err != nil {
		t.Fatal(err)
	}
	pwsh := AppPatchIdentifier(ManagerWinget, "Microsoft.PowerShell")
	chrome := AppPatchIdentifier(ManagerWinget, "Google.Chrome")

	liveHub := hub.New()
	liveHub.Add(agent.ID, nil)
	svc := New(st, jobs.New(st, liveHub), nil)

	update := func() *models.Job {
		t.Helper()
		if err := svc.DispatchAppUpdates(ctx, agent.ID, []string{pwsh, chrome}); err != nil {
			t.Fatal(err)
		}
		return lastSoftwareJob(t, st, db, agent.ID, KindUpdate)
	}
	mismatch := "winget exit code -1978335090: A newer version was found, but the install technology is different from the current version installed."
	failed := resultMarker + pwsh + "\tfail\t" + mismatch + "\n" + resultMarker + chrome + "\tfail\twinget exit code 5\n"

	j := update()
	svc.OnJobResult(ctx, j, failed, true)
	fix := lastSoftwareJob(t, st, db, agent.ID, KindFix)
	if fix == nil {
		t.Fatal("no fix job was started")
	}
	if fix.RequiresApproval {
		t.Fatal("the fix waits for approval")
	}
	if !strings.Contains(fix.Script, "download --id 'Microsoft.PowerShell'") {
		t.Fatalf("fix script:\n%s", fix.Script)
	}
	if got := countSoftwareJobs(t, db, agent.ID, KindFix); got != 1 {
		t.Fatalf("%d fix jobs, want 1: Chrome's failure has no fix", got)
	}
	if status, detail := appPatch(t, db, agent.ID, pwsh); status != models.PatchStatusInstalling || detail != FixingInstallType {
		t.Fatalf("PowerShell update = %s %q", status, detail)
	}

	// The same failure again does not start another fix.
	j = update()
	svc.OnJobResult(ctx, j, failed, true)
	if got := countSoftwareJobs(t, db, agent.ID, KindFix); got != 1 {
		t.Fatalf("%d fix jobs after a second failure, want 1", got)
	}

	// A failed fix is reported, and not fixed again.
	svc.OnJobResult(ctx, fix, resultMarker+pwsh+"\tfail\tcould not download the MSIX: winget exit code 5\n", true)
	if status, detail := appPatch(t, db, agent.ID, pwsh); status != models.PatchStatusFailed || !strings.Contains(detail, "could not download") {
		t.Fatalf("PowerShell update after a failed fix = %s %q", status, detail)
	}
	if got := countSoftwareJobs(t, db, agent.ID, KindFix); got != 1 {
		t.Fatalf("%d fix jobs after the fix failed, want 1", got)
	}

	// A fix that works installs the update.
	svc.OnJobResult(ctx, fix, resultMarker+pwsh+"\tok\t\n", true)
	if status, _ := appPatch(t, db, agent.ID, pwsh); status != models.PatchStatusInstalled {
		t.Fatalf("PowerShell update after the fix = %s", status)
	}
}

func lastSoftwareJob(t *testing.T, st *store.Store, db *pgxpool.Pool, agentID, kind string) *models.Job {
	t.Helper()
	var id string
	err := db.QueryRow(context.Background(), `SELECT job_id FROM software_jobs WHERE agent_id=$1 AND kind=$2
		ORDER BY created_at DESC LIMIT 1`, agentID, kind).Scan(&id)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	j, err := st.GetJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func countSoftwareJobs(t *testing.T, db *pgxpool.Pool, agentID, kind string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM software_jobs WHERE agent_id=$1 AND kind=$2`,
		agentID, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func appPatch(t *testing.T, db *pgxpool.Pool, agentID, identifier string) (status, detail string) {
	t.Helper()
	if err := db.QueryRow(context.Background(), `SELECT ap.status, ap.error FROM agent_patches ap
		JOIN patches p ON p.id=ap.patch_id WHERE ap.agent_id=$1 AND p.identifier=$2`, agentID, identifier).Scan(&status, &detail); err != nil {
		t.Fatal(err)
	}
	return status, detail
}
