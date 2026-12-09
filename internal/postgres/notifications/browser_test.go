package notifications_test

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestNotificationsBrowser(t *testing.T) {
	script := os.Getenv("OXICLOUD_R3E_BROWSER_SCRIPT")
	if script == "" || os.Getenv("OXICLOUD_R3E_SPA") == "" {
		t.Skip("set OXICLOUD_R3E_BROWSER_SCRIPT and OXICLOUD_R3E_SPA to run the isolated browser acceptance")
	}
	for _, mode := range []string{"shared", "per-tab"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			worker, stop := context.WithCancel(ctx)
			stopped := make(chan error, 1)
			go func() { stopped <- f.outbox.Work(worker) }()
			defer func() { stop(); <-stopped }()
			cmd := exec.CommandContext(ctx, "node", script)
			cmd.Env = append(os.Environ(), "R3E_MODE="+mode, "R3E_ORIGIN="+f.http.URL,
				"R3E_MEMBER="+f.member, "R3E_FOLDER="+f.folder, "R3E_GRANT="+f.grant,
				"R3E_CONTROL="+f.control)
			output, err := cmd.CombinedOutput()
			t.Logf("%s", output)
			must(t, err)
		})
	}
}
