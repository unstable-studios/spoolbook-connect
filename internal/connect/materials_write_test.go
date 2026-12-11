package connect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/unstable-studios/spoolbook-connect/internal/twins"
)

// scripted answers each call with the next canned response and keeps what
// was sent.
type scripted struct {
	answers []routesapi.Response
	sent    []routesapi.CallParams
}

func (s *scripted) Call(_ context.Context, p routesapi.CallParams) (routesapi.Response, error) {
	s.sent = append(s.sent, p)
	if len(s.answers) == 0 {
		return routesapi.Response{Status: http.StatusInternalServerError}, nil
	}

	res := s.answers[0]
	s.answers = s.answers[1:]

	return res, nil
}

func ok(body string) routesapi.Response {
	return routesapi.Response{Status: http.StatusOK, Body: []byte(body)}
}

func refusal(status int, code string) routesapi.Response {
	return routesapi.Response{Status: status, Body: []byte(`{"type":"about:blank","status":` +
		jsonInt(status) + `,"code":"` + code + `","title":"t","detail":"d","params":{},"retryable":false}`)}
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

func sentBody(t *testing.T, p routesapi.CallParams) map[string]any {
	t.Helper()

	var body map[string]any
	if err := json.Unmarshal(p.Body, &body); err != nil {
		t.Fatalf("body %q: %v", p.Body, err)
	}

	return body
}

func TestAddSendsOneSpoolAsTheModule(t *testing.T) {
	c := &scripted{answers: []routesapi.Response{ok(`{"added":1,"ids":[42]}`)}}

	id, err := Materials{Caller: c}.Add(context.Background(), twins.Draft{
		Material: "mat", Package: "pkg", Remaining: 750, Notes: "spoolbook: a/b/c",
	})
	if err != nil || id != 42 {
		t.Fatalf("id %d err %v", id, err)
	}

	p := c.sent[0]
	if p.Method != http.MethodPost || p.Path != "/spools" || p.Principal != "" || p.Module != MaterialsNamespace {
		t.Fatalf("call %+v", p)
	}

	body := sentBody(t, p)
	if body["material_uuid"] != "mat" || body["package_uuid"] != "pkg" || body["quantity"] != float64(1) ||
		body["remaining_weight_g"] != float64(750) || body["notes"] != "spoolbook: a/b/c" {
		t.Fatalf("body %v", body)
	}
}

func TestAddReadsAnUnknownMaterial(t *testing.T) {
	c := &scripted{answers: []routesapi.Response{refusal(http.StatusNotFound, CodeNotFound)}}

	_, err := Materials{Caller: c}.Add(context.Background(), twins.Draft{Material: "gone"})
	if !errors.Is(err, twins.ErrNoMaterial) || !RefusedWith(err, CodeNotFound) {
		t.Fatalf("err %v", err)
	}
}

func TestPatchSendsOnlyWhatChanges(t *testing.T) {
	c := &scripted{answers: []routesapi.Response{ok(`{}`)}}
	archived, reason := true, "consumed"

	if err := (Materials{Caller: c}).Patch(context.Background(), 7, twins.Patch{Archived: &archived, Reason: &reason}); err != nil {
		t.Fatal(err)
	}

	body := sentBody(t, c.sent[0])
	if c.sent[0].Method != http.MethodPatch || c.sent[0].Path != "/spools/7" || len(body) != 2 ||
		body["archived"] != true || body["archive_reason"] != "consumed" {
		t.Fatalf("call %+v body %v", c.sent[0], body)
	}
}

func TestMergeRefusalKeepsItsCode(t *testing.T) {
	c := &scripted{answers: []routesapi.Response{refusal(http.StatusConflict, CodeMergeRefused)}}

	err := Materials{Caller: c}.Merge(context.Background(), 3, 9)
	if !RefusedWith(err, CodeMergeRefused) || c.sent[0].Path != "/spools/3/merge" || sentBody(t, c.sent[0])["into"] != float64(9) {
		t.Fatalf("err %v call %+v", err, c.sent[0])
	}
}

func TestCustomMakesAnFFFMaterial(t *testing.T) {
	c := &scripted{answers: []routesapi.Response{ok(`{"uuid":"u-1","name":"PLA Orange"}`)}}

	uuid, err := Materials{Caller: c}.Custom(context.Background(), twins.Custom{
		Key: "k", Name: "PLA Orange", Brand: "Prusament", Type: "PLA", Color: "#ff6a13ff",
	})
	body := sentBody(t, c.sent[0])

	if err != nil || uuid != "u-1" || body["class"] != "FFF" || body["color_rgba"] != "#ff6a13ff" || body["brand_name"] != "Prusament" {
		t.Fatalf("uuid %q err %v body %v", uuid, err, body)
	}
}

func TestStockReadsEveryTwinField(t *testing.T) {
	c := &scripted{answers: []routesapi.Response{ok(`{"spools":[
		{"id":1,"uuid":"tag","source":"printer","material_uuid":"m","material_source":"catalogue","material_name":"PLA Galaxy Black",
		 "brand_name":"Prusament","type":"PLA","color_rgba":"#1b1b1fff","package_uuid":"p","remaining_weight_g":12.5,
		 "notes":"n","archived_at":null,"tool":{"device":"d","tool":0}},
		{"id":2,"archived_at":"2026-12-01T00:00:00Z","tool":null}],"total":2}`)}}

	stock, err := Materials{Caller: c}.Stock(context.Background())
	if err != nil || len(stock) != 2 {
		t.Fatalf("stock %+v err %v", stock, err)
	}

	a, b := stock[0], stock[1]
	if a.UUID != "tag" || a.Source != "printer" || a.PackageUUID != "p" || a.Remaining != 12.5 || !a.OnTool || a.Archived {
		t.Fatalf("first %+v", a)
	}

	if !b.Archived || b.OnTool {
		t.Fatalf("second %+v", b)
	}
}

func TestGTINIsEmptyWhenUnreadable(t *testing.T) {
	c := &scripted{answers: []routesapi.Response{
		ok(`{"packages":[{"uuid":"p","gtin":"8594173675698"}]}`),
		refusal(http.StatusNotFound, CodeNotFound),
	}}
	m := Materials{Caller: c}

	if g := m.GTIN(context.Background(), "mat", "p"); g != "8594173675698" || c.sent[0].Path != "/materials/mat" {
		t.Fatalf("gtin %q", g)
	}

	if g := m.GTIN(context.Background(), "mat", "p"); g != "" {
		t.Fatalf("gtin %q for a refused read", g)
	}
}
