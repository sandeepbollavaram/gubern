package breakglass

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Real multiprocess tests: the test binary re-runs itself as a helper
// process (BG_HELPER) that opens the same journal file. These exercise the
// OS lock (LockFileEx on Windows, flock elsewhere), crashes while holding it,
// torn writes, concurrent writers and hard kills mid-write, with separate
// processes rather than goroutines.

func TestMain(m *testing.M) {
	if mode := os.Getenv("BG_HELPER"); mode != "" {
		os.Exit(helperMain(mode, os.Getenv("BG_PATH")))
	}
	os.Exit(m.Run())
}

func helperMain(mode, path string) int {
	n, _ := strconv.Atoi(os.Getenv("BG_N"))
	open := func() (*Journal, error) {
		deadline := time.Now().Add(20 * time.Second)
		for {
			j, err := OpenJournal(path, testKey)
			if err == nil || !errors.Is(err, ErrJournalInUse) || time.Now().After(deadline) {
				return j, err
			}
			time.Sleep(time.Duration(5+os.Getpid()%7) * time.Millisecond)
		}
	}
	appendOne := func(j *Journal, i int) error {
		_, err := j.Append(Record{Kind: "operation.refused", Outcome: fmt.Sprintf("pid %d record %d", os.Getpid(), i)}, time.Now())
		return err
	}
	switch mode {
	case "hold": // open, append n, say ready, hold until stdin closes
		j, err := OpenJournal(path, testKey)
		if err != nil {
			fmt.Println("error", err)
			return 2
		}
		for i := 0; i < n; i++ {
			if err := appendOne(j, i); err != nil {
				return 3
			}
		}
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		_ = j.Close()
		return 0
	case "crash": // open, append n, exit without closing
		j, err := OpenJournal(path, testKey)
		if err != nil {
			return 2
		}
		for i := 0; i < n; i++ {
			_ = appendOne(j, i)
		}
		os.Exit(7)
	case "torn": // append n, then die halfway through writing a record
		j, err := OpenJournal(path, testKey)
		if err != nil {
			return 2
		}
		for i := 0; i < n; i++ {
			_ = appendOne(j, i)
		}
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		_, _ = f.WriteString(`{"seq":99,"time":"2026-11-15T01:00:00Z","kind":"operation.al`)
		_ = f.Sync()
		os.Exit(9)
	case "race": // n rounds of open, append one, close
		for i := 0; i < n; i++ {
			j, err := open()
			if err != nil {
				fmt.Println("error", err)
				return 2
			}
			if err := appendOne(j, i); err != nil {
				fmt.Println("error", err)
				return 3
			}
			if err := j.Close(); err != nil {
				return 4
			}
		}
		return 0
	case "hammer": // append until killed
		j, err := OpenJournal(path, testKey)
		if err != nil {
			return 2
		}
		fmt.Println("ready")
		for i := 0; ; i++ {
			if err := appendOne(j, i); err != nil {
				return 3
			}
		}
	}
	return 1
}

func helper(t *testing.T, mode, path string, n int) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^$")
	cmd.Env = append(os.Environ(), "BG_HELPER="+mode, "BG_PATH="+path, "BG_N="+strconv.Itoa(n))
	return cmd
}

func waitReady(t *testing.T, cmd *exec.Cmd) (stop func()) {
	t.Helper()
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		_ = cmd.Process.Kill()
		t.Fatalf("helper not ready: %q %v", line, err)
	}
	return func() { _ = in.Close(); _ = cmd.Wait() }
}

// Another process holding the journal: this one can't open it; once that
// process closes it, this one can, and the chain continues.
func TestMultiprocess_ExclusiveLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emergency.journal")
	stop := waitReady(t, helper(t, "hold", path, 3))
	if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalInUse) {
		stop()
		t.Fatalf("opened while another process held the lock: %v", err)
	}
	stop()
	j, err := OpenJournal(path, testKey)
	if err != nil {
		t.Fatalf("after the other process closed: %v", err)
	}
	if _, err := j.Append(Record{Kind: "operation.refused", Outcome: "parent"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	if n, err := VerifyJournal(path, testKey); err != nil || n != 4 {
		t.Fatalf("verify = %d %v", n, err)
	}
}

// A process that dies holding the lock (no Close): the OS releases the lock
// and the records it wrote are intact.
func TestMultiprocess_CrashWhileHoldingLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emergency.journal")
	cmd := helper(t, "crash", path, 2)
	if err := cmd.Run(); err == nil {
		t.Fatal("the crash helper exited cleanly")
	}
	j, err := OpenJournal(path, testKey)
	if err != nil {
		t.Fatalf("lock not recovered after a crash: %v", err)
	}
	_ = j.Close()
	if n, err := VerifyJournal(path, testKey); err != nil || n != 2 {
		t.Fatalf("verify = %d %v", n, err)
	}
}

// A process that dies halfway through a record: the journal refuses to open
// (needs maintenance) rather than silently dropping or repairing anything.
func TestMultiprocess_TornWriteOnCrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emergency.journal")
	_ = helper(t, "torn", path, 2).Run()
	if _, err := OpenJournal(path, testKey); !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("a torn journal opened: %v", err)
	}
}

// Several processes appending in turns: every record lands once, in one
// unbroken chain, with no duplicate sequence numbers, and the anchor agrees.
func TestMultiprocess_ConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emergency.journal")
	const procs, each = 6, 5
	var wg sync.WaitGroup
	errs := make(chan string, procs)
	for i := 0; i < procs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := helper(t, "race", path, each).CombinedOutput()
			if err != nil {
				errs <- fmt.Sprintf("%v %s", err, out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error("helper:", e)
	}
	recs, torn, err := readJournal(path, testKey)
	if err != nil || torn || len(recs) != procs*each {
		t.Fatalf("records = %d torn=%v err=%v", len(recs), torn, err)
	}
	seen := map[uint64]bool{}
	outcomes := map[string]bool{}
	for i, r := range recs {
		if r.Seq != uint64(i+1) || seen[r.Seq] {
			t.Fatalf("sequence broken at %d: %d", i, r.Seq)
		}
		seen[r.Seq] = true
		if outcomes[r.Outcome] {
			t.Fatalf("duplicate record %q", r.Outcome)
		}
		outcomes[r.Outcome] = true
	}
	j, err := OpenJournal(path, testKey) // the anchor matches the chain
	if err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
}

// A writer killed at an arbitrary point: the journal either opens and
// verifies, or refuses to open as broken (a torn tail). It is never opened
// in an inconsistent state.
func TestMultiprocess_KilledMidWrite(t *testing.T) {
	outcomes := map[string]int{}
	for round := 0; round < 5; round++ {
		path := filepath.Join(t.TempDir(), "emergency.journal")
		cmd := helper(t, "hammer", path, 0)
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = bufio.NewReader(out).ReadString('\n')
		time.Sleep(time.Duration(20+round*15) * time.Millisecond)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		j, err := OpenJournal(path, testKey)
		switch {
		case err == nil:
			_ = j.Close()
			if _, verr := VerifyJournal(path, testKey); verr != nil {
				t.Fatalf("round %d: opened but doesn't verify: %v", round, verr)
			}
			outcomes["clean"]++
		case errors.Is(err, ErrJournalBroken):
			outcomes["torn, refused"]++
		default:
			t.Fatalf("round %d: unexpected %v", round, err)
		}
	}
	t.Logf("after a kill: %v", outcomes)
}
