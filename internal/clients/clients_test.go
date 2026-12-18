package clients

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Output as chronyc 4.3 prints it: the console's own command traffic from
// localhost, and two LAN clients (documentation addresses).
const sample = `127.0.0.1,0,0,127,127,4294967295,11,0,-5,121
192.0.2.10,412,3,4,127,9,0,0,127,4294967295
192.0.2.11,20,0,6,127,40,0,0,127,4294967295
`

func TestParseClients(t *testing.T) {
	cs, err := ParseClients(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Fatalf("%d clients, want 2 (command-only rows left out): %+v", len(cs), cs)
	}
	c := cs[0]
	if c.Address != "192.0.2.10" || c.Hits != 412 || c.Dropped != 3 {
		t.Errorf("first client %+v", c)
	}
	if c.Interval == nil || *c.Interval != 16 {
		t.Errorf("interval %v, want 16 s (2^4)", c.Interval)
	}
	if c.LastSeen == nil || *c.LastSeen != 9 {
		t.Errorf("last seen %v, want 9", c.LastSeen)
	}
}

func TestParseClientsUnknownFigures(t *testing.T) {
	cs, err := ParseClients(strings.NewReader("192.0.2.12,1,0,127,127,4294967295,0,0,127,4294967295\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cs[0].Interval != nil || cs[0].LastSeen != nil {
		t.Errorf("figures chronyc has none for should be nil: %+v", cs[0])
	}
}

func TestParseServerStats(t *testing.T) {
	ss, err := ParseServerStats(strings.NewReader("1520,4,23,0,0,0,0,0,0,0,0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if ss.NTPReceived != 1520 || ss.NTPDropped != 4 {
		t.Errorf("%+v", ss)
	}
}

func TestReadMissingIsNotAnError(t *testing.T) {
	rep, err := Read(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.UpdatedAt.IsZero() || rep.Clients != nil {
		t.Errorf("a timer that never ran should give an empty report: %+v", rep)
	}
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ClientsFile), []byte(sample), 0o644)
	os.WriteFile(filepath.Join(dir, ServerStatsFile), []byte("10,1,2,0,0,0,0,0,0,0,0\n"), 0o644)
	rep, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Clients) != 2 || rep.ServerStats == nil || rep.ServerStats.NTPReceived != 10 || rep.UpdatedAt.IsZero() {
		t.Errorf("%+v", rep)
	}
}
