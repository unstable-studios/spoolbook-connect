package connect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// listTools answers PrinterTools from fixed rows, and records who asked for
// which printer.
type listTools struct {
	rows  []PrinterTool
	err   error
	asked []string
}

func (l *listTools) PrinterTools(_ context.Context, principal, deviceID string) ([]PrinterTool, error) {
	l.asked = append(l.asked, principal+" "+deviceID)
	if l.err != nil {
		return nil, l.err
	}

	return l.rows, nil
}

func TestPrinterToolsRoute(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	rt, h := newRoutes()
	tools := &listTools{rows: []PrinterTool{
		{DeviceID: "core-one-red", ToolID: "1"},
		{DeviceID: "core-one-red", ToolID: "0", MaterialName: "PLA Galaxy Black", BrandName: "Prusament", Type: "PLA", SpoolID: ptr(1), Remaining: grams(640), Full: grams(1000)},
		{DeviceID: "core-one-red", ToolID: "0.1", SpoolID: ptr(2), Remaining: grams(300)},
	}}
	rt.Tools = tools
	_ = rt.Links.Put(ctx, bridgekit.Link{OutsideSpool: 1, Spool: spoolbook.Spool{Brand: "prusament", Filament: "pla-old", Spool: "s1"}})

	read := func() []ToolRow {
		t.Helper()

		w := do(h, http.MethodGet, "/printers/core-one-red/tools", "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("tools = %d %s", w.Code, w.Body)
		}

		var got struct{ Tools []ToolRow }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}

		return got.Tools
	}

	// no library set up: the link, but no page to open
	got := read()
	if len(got) != 3 || got[0].ToolID != "0" || got[1].ToolID != "0.1" || got[2].ToolID != "1" {
		t.Fatalf("order = %+v", got)
	}

	if got[0].Link == nil || got[0].Link.String() != "prusament/pla-old/s1" || got[0].Page != "" || *got[0].Remaining != 640 || *got[0].Full != 1000 {
		t.Errorf("linked tool = %+v", got[0])
	}

	if got[1].Link != nil || got[2].SpoolID != nil {
		t.Errorf("unlinked and empty tools = %+v %+v", got[1], got[2])
	}

	if tools.asked[0] != "user:operator core-one-red" {
		t.Errorf("asked = %v", tools.asked)
	}

	// a library set up and not read yet: the page is the link's own path
	rt.SetLibrary(&fakeLibrary{lib: testLibraryOf()})
	if got = read(); got[0].LinkMovedTo != "" || got[0].Page != "https://spoolbook.example/app/spool/prusament/pla-old/s1" {
		t.Errorf("unread = %+v", got[0])
	}

	// once the library is read: the page is where the spool moved to
	if _, _, err := rt.Library(ctx); err != nil {
		t.Fatal(err)
	}

	got = read()
	if got[0].LinkMovedTo != "prusament/pla/s1" || got[0].Page != "https://spoolbook.example/app/spool/prusament/pla/s1" {
		t.Errorf("moved = %+v", got[0])
	}
}

func TestPrinterToolsWhenMaterialsCantBeRead(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	if w := do(h, http.MethodGet, "/printers/p/tools", "", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no lister = %d", w.Code)
	}

	rt.Tools = &listTools{err: errors.New("materials /printers/tools answered 503")}
	w := do(h, http.MethodGet, "/printers/p/tools", "", "")
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "spoolbook-connect/materials") {
		t.Errorf("down = %d %s", w.Code, w.Body)
	}
}

func TestMaterialsPrinterToolsKeepsWhatIsOnTheTool(t *testing.T) {
	t.Parallel()

	m := Materials{Caller: &fakeCaller{raw: `{"tools":[{"device_id":"p1","tool_id":"1","spool_id":5,"from_nfc":false},{"device_id":"p1","tool_id":"0","material_name":"PLA Galaxy Black","brand_name":"Prusament","type":"PLA","color_rgba":"#3d3e3dff","from_nfc":true,"spool_id":3,"remaining_weight_g":412.5,"full_weight_g":1000},{"device_id":"p2","tool_id":"0","from_nfc":false}],"total":2}`}}

	tools, err := m.PrinterTools(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}

	if len(tools) != 2 || tools[0].Remaining != nil {
		t.Fatalf("tools = %+v", tools)
	}

	tools = tools[1:]
	if len(tools) != 1 || tools[0].BrandName != "Prusament" || tools[0].ColorRGBA != "#3d3e3dff" || *tools[0].SpoolID != 3 || *tools[0].Remaining != 412.5 || *tools[0].Full != 1000 {
		t.Fatalf("tools = %+v", tools)
	}

	// the bridge's view of the same answer; a tool with no amount reads 0
	bridged, err := m.Tools(context.Background(), "p1")
	if err != nil || len(bridged) != 2 || bridged[0].Remaining != 0 || *bridged[0].SpoolID != 5 || bridged[1].Remaining != 412.5 {
		t.Fatalf("bridge tools = %+v, %v", bridged, err)
	}
}

func TestToolOrder(t *testing.T) {
	t.Parallel()

	ids := []string{"10", "1", "0.2", "x", "0", "0.10", "0.1"}
	want := "x 0 0.1 0.2 0.10 1 10"

	sorted := append([]string(nil), ids...)
	for i := range sorted {
		for j := i + 1; j < len(sorted); j++ {
			if toolBefore(sorted[j], sorted[i]) {
				sorted[i], sorted[j] = sorted[j], sorted[i]
			}
		}
	}

	if got := strings.Join(sorted, " "); got != want {
		t.Errorf("order = %s, want %s", got, want)
	}
}
