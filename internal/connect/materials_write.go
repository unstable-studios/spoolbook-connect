package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/unstable-studios/spoolbook-connect/internal/match"
	"github.com/unstable-studios/spoolbook-connect/internal/twins"
)

// Materials' writes are not its public contract (its README, "For other
// extensions"): every one goes through send, and the e2e run covers them.

// Refusal is Materials refusing a call (an RFC 9457 problem document).
type Refusal struct {
	Status    int    `json:"status"`
	Code      string `json:"code"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Retryable bool   `json:"retryable"`
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("materials refused (%d %s): %s", r.Status, r.Code, r.Detail)
}

// Materials' codes this module acts on.
const (
	CodeNotFound      = "materials/NOT_FOUND"
	CodeMergeRefused  = "materials/MERGE_REFUSED"
	CodeSpoolAssigned = "materials/SPOOL_ASSIGNED"
	CodeSpoolArchived = "materials/SPOOL_ARCHIVED"
)

// RefusedWith reports whether err is Materials refusing with code.
func RefusedWith(err error, code string) bool {
	var r *Refusal

	return errors.As(err, &r) && r.Code == code
}

// send makes one call with a JSON body and reads a JSON answer into into
// (nil for none).
func (m Materials) send(ctx context.Context, method, path string, body, into any) error {
	var raw []byte

	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}

	res, err := m.Caller.Call(ctx, routesapi.CallParams{
		Module: MaterialsNamespace, Principal: m.Principal,
		Method: method, Path: path, Body: raw,
		Headers: map[string][]string{"Accept": {"application/json"}, "Content-Type": {"application/json"}},
	})
	if err != nil {
		return fmt.Errorf("materials %s %s: %w", method, path, err)
	}

	if res.Status != 0 && (res.Status < 200 || res.Status > 299) {
		refusal := &Refusal{Status: res.Status}
		if json.Unmarshal(res.Body, refusal) != nil || refusal.Code == "" {
			return fmt.Errorf("materials %s %s answered %d: %.200s", method, path, res.Status, res.Body)
		}

		return refusal
	}

	if into == nil {
		return nil
	}

	if err := json.Unmarshal(res.Body, into); err != nil {
		return fmt.Errorf("materials %s %s: %w", method, path, err)
	}

	return nil
}

// stockSpool is a Materials spool as GET /spools answers it, every field
// twinning reads.
type stockSpool struct {
	ID             int64           `json:"id"`
	UUID           string          `json:"uuid"`
	Source         string          `json:"source"`
	MaterialUUID   string          `json:"material_uuid"`
	MaterialSource string          `json:"material_source"`
	MaterialName   string          `json:"material_name"`
	BrandName      string          `json:"brand_name"`
	Type           string          `json:"type"`
	ColorRGBA      string          `json:"color_rgba"`
	PackageUUID    string          `json:"package_uuid"`
	Remaining      float64         `json:"remaining_weight_g"`
	LocationID     *int64          `json:"location_id"`
	Notes          string          `json:"notes"`
	ArchivedAt     *string         `json:"archived_at"`
	Tool           json.RawMessage `json:"tool"`
}

// Stock returns every spool, archived ones with them (GET /spools, every
// page).
func (m Materials) Stock(ctx context.Context) ([]twins.MSpool, error) {
	var out []twins.MSpool

	offset := 0
	for range maxPages {
		var rows struct {
			Spools []stockSpool `json:"spools"`
			Next   *int         `json:"next"`
		}
		if err := m.get(ctx, "/spools", page(offset), &rows); err != nil {
			return nil, err
		}

		for _, s := range rows.Spools {
			out = append(out, twins.MSpool{
				Spool: match.Spool{
					ID: s.ID, UUID: s.UUID, Source: s.Source, MaterialUUID: s.MaterialUUID,
					MaterialSource: s.MaterialSource, PackageUUID: s.PackageUUID, Brand: s.BrandName,
					Material: s.MaterialName, Type: s.Type, ColorRGBA: s.ColorRGBA, Remaining: s.Remaining,
				},
				Notes: s.Notes, Archived: s.ArchivedAt != nil, LocationID: s.LocationID,
				OnTool: len(s.Tool) > 0 && string(s.Tool) != "null",
			})
		}

		if rows.Next == nil || *rows.Next <= offset {
			return out, nil
		}

		offset = *rows.Next
	}

	return out, nil
}

// Add adds one spool (POST /spools, quantity 1). An unknown material is
// twins.ErrNoMaterial.
func (m Materials) Add(ctx context.Context, d twins.Draft) (int64, error) {
	body := map[string]any{
		"material_uuid": d.Material, "remaining_weight_g": d.Remaining, "quantity": 1, "notes": d.Notes,
	}
	if d.Package != "" {
		body["package_uuid"] = d.Package
	}

	var added struct {
		IDs []int64 `json:"ids"`
	}

	err := m.send(ctx, http.MethodPost, "/spools", body, &added)
	if RefusedWith(err, CodeNotFound) {
		return 0, fmt.Errorf("%w: %w", twins.ErrNoMaterial, err)
	}

	if err != nil {
		return 0, err
	}

	if len(added.IDs) != 1 {
		return 0, fmt.Errorf("materials added %d spools, not one", len(added.IDs))
	}

	return added.IDs[0], nil
}

// Patch changes a spool (PATCH /spools/{id}).
func (m Materials) Patch(ctx context.Context, id int64, p twins.Patch) error {
	body := map[string]any{}

	if p.Archived != nil {
		body["archived"] = *p.Archived
	}

	if p.Reason != nil {
		body["archive_reason"] = *p.Reason
	}

	if p.ReasonNote != nil {
		body["archive_reason_note"] = *p.ReasonNote
	}

	if p.LocationID != nil {
		body["location_id"] = *p.LocationID
	}

	if p.Remaining != nil {
		body["remaining_weight_g"] = *p.Remaining
	}

	return onTool(m.send(ctx, http.MethodPatch, "/spools/"+strconv.FormatInt(id, 10), body, nil))
}

// Custom makes a custom material, which only this module sees in Materials'
// list; its spools show to everyone (POST /custom-materials).
func (m Materials) Custom(ctx context.Context, c twins.Custom) (string, error) {
	body := map[string]any{"name": c.Name, "class": "FFF", "brand_name": c.Brand, "type": c.Type}
	if c.Color != "" {
		body["color_rgba"] = c.Color
	}

	var made struct {
		UUID string `json:"uuid"`
	}

	if err := m.send(ctx, http.MethodPost, "/custom-materials", body, &made); err != nil {
		return "", err
	}

	if made.UUID == "" {
		return "", errors.New("materials made a custom material with no uuid")
	}

	return made.UUID, nil
}

// Merge folds spool id into the printer spool into (POST /spools/{id}/merge).
// A refused merge is twins.ErrMergeRefused, a spool on a tool twins.ErrOnTool.
func (m Materials) Merge(ctx context.Context, id, into int64) error {
	return onTool(m.send(ctx, http.MethodPost, "/spools/"+strconv.FormatInt(id, 10)+"/merge", map[string]any{"into": into}, nil))
}

// onTool marks Materials' refusals the runner waits out or works around.
func onTool(err error) error {
	switch {
	case RefusedWith(err, CodeSpoolAssigned):
		return fmt.Errorf("%w: %w", twins.ErrOnTool, err)
	case RefusedWith(err, CodeMergeRefused):
		return fmt.Errorf("%w: %w", twins.ErrMergeRefused, err)
	case RefusedWith(err, CodeSpoolArchived):
		return fmt.Errorf("%w: %w", twins.ErrArchived, err)
	}

	return err
}

// GTIN is a catalogue package's GTIN (GET /materials/{uuid}), empty when it
// has none or can't be read.
func (m Materials) GTIN(ctx context.Context, material, pkg string) string {
	var detail struct {
		Packages []struct {
			UUID string `json:"uuid"`
			GTIN string `json:"gtin"`
		} `json:"packages"`
	}

	if err := m.get(ctx, "/materials/"+url.PathEscape(material), nil, &detail); err != nil {
		return ""
	}

	for _, p := range detail.Packages {
		if p.UUID == pkg {
			return p.GTIN
		}
	}

	return ""
}
