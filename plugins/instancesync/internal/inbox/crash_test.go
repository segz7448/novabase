package inbox

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

var crashWindow = Window{Sender: "nova-remote-unique", Epoch: "nova-remote-epoch", Head: 1}

func TestKillAfterMutationBeforeReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a child process")
	}
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(Install(app))
	check(Enroll(app, crashWindow.Sender, crashWindow.Epoch, 0))
	_, err = app.DB().NewQuery(`CREATE TABLE sync_crash (n INTEGER NOT NULL)`).Execute()
	check(err)
	check(app.ResetBootstrapState())
	binary, err := os.Executable()
	check(err)
	cmd := exec.Command(binary, "-test.run=^TestDurabilityChild$")
	cmd.Env = append(os.Environ(), "NOVABASE_INBOX_TEST_CHILD="+app.DataDir())
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	check(err)
	check(cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ready := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(stdout)
		if s.Scan() {
			ready <- s.Text()
		} else {
			ready <- ""
		}
	}()
	select {
	case msg := <-ready:
		if msg != "AFTER_SQL_BEFORE_RECEIPT" {
			t.Fatalf("child failed before fault point: %q", msg)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("child did not reach fault point")
	}
	check(cmd.Process.Kill())
	if err := cmd.Wait(); err == nil {
		t.Fatal("child exited normally")
	}
	check(app.Bootstrap())
	var n int
	check(app.DB().NewQuery(`SELECT count(*) FROM sync_crash`).Row(&n))
	if n != 0 {
		t.Fatal("partial child mutation survived", n)
	}
	if replay, err := Apply(app, crashWindow, crashMutation); replay || err != nil {
		t.Fatal("crashed window did not retry", replay, err)
	}
	check(app.DB().NewQuery(`SELECT count(*) FROM sync_crash`).Row(&n))
	if n != 2 {
		t.Fatal("expected atomic replay", n)
	}
}

func crashMutation(tx core.App) error {
	_, err := tx.DB().NewQuery(`INSERT INTO sync_crash VALUES(1),(2)`).Execute()
	return err
}

func TestDurabilityChild(t *testing.T) {
	dir := os.Getenv("NOVABASE_INBOX_TEST_CHILD")
	if dir == "" {
		return
	}
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: dir})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	_, err := Apply(app, crashWindow, func(tx core.App) error {
		if err := crashMutation(tx); err != nil {
			return err
		}
		fmt.Println("AFTER_SQL_BEFORE_RECEIPT")
		// A timer ensures a lifecycle bug in the parent cannot leave this process
		// waiting forever. The test must kill it before this transaction ends.
		time.Sleep(30 * time.Second)
		return fmt.Errorf("fault injection process was not killed")
	})
	t.Fatal(err)
}
