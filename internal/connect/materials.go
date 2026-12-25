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

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

// MaterialsNamespace is the Materials extension's namespace, where its routes
// are mounted and its events are typed.
const MaterialsNamespace = "com.github.aux.prusa3d.materials"

// The Materials events this module reads.
const (
	TypeMaterialsSpool = MaterialsNamespace + ".spool"
	TypeMaterialsTool  = MaterialsNamespace + ".tool"
)

// pageLimit is the most rows a Materials list answers at once.
const pageLimit = 100

// maxPages bounds a walk through a paged list (2000 spools is Materials' own
// default limit).
const maxPages = 30

// errRefused is Connect or Materials answering a read with a no, which asking
// again won't change soon.
var errRefused = errors.New("refused")

// Caller makes one routes.call (routesapi.Client).
type Caller interface {
	Call(ctx context.Context, params routesapi.CallParams) (routesapi.Response, error)
}

// Materials reads the Materials extension through the host.
type Materials struct {
	Caller Caller
	// Principal is who a call runs as; empty is this module.
	Principal string
}

// As returns the same client acting for a person.
func (m Materials) As(principal string) Materials {
	return Materials{Caller: m.Caller, Principal: principal}
}

// get makes one call: a page of a list, so a long walk has the time for each.
// Connect ends a call to Materials after 10 s itself. The timeout is for one
// Connect never answers.
func (m Materials) get(ctx context.Context, path string, query url.Values, into any) error {
	ctx, cancel := context.WithTimeout(ctx, bridge.CallTimeout)
	defer cancel()

	res, err := m.Caller.Call(ctx, routesapi.CallParams{
		Module: MaterialsNamespace, Principal: m.Principal,
		Method: http.MethodGet, Path: path, Query: query.Encode(),
		Headers: map[string][]string{"Accept": {"application/json"}},
	})
	if err != nil {
		// not ErrCallUnavailable, which is Materials down or starting
		for _, no := range []error{routesapi.ErrCallNotDeclared, routesapi.ErrCallDenied, routesapi.ErrCallInvalid} {
			if errors.Is(err, no) {
				return fmt.Errorf("materials %s: %w: %w", path, errRefused, err)
			}
		}

		return fmt.Errorf("materials %s: %w", path, err)
	}

	if res.Status != 0 && (res.Status < 200 || res.Status > 299) {
		err := fmt.Errorf("materials %s answered %d: %.200s", path, res.Status, res.Body)
		if res.Status >= 400 && res.Status < 500 && res.Status != http.StatusRequestTimeout && res.Status != http.StatusTooManyRequests {
			return fmt.Errorf("%w: %w", errRefused, err)
		}

		return err
	}

	if err := json.Unmarshal(res.Body, into); err != nil {
		return fmt.Errorf("materials %s: %w", path, err)
	}

	return nil
}

func page(offset int) url.Values {
	return url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageLimit)}}
}

// PrinterTool is one printer tool as Materials answers it (ToolRow in its
// openapi.json): what is on it, and the spool and what is left of it.
type PrinterTool struct {
	DeviceID string `json:"device_id"`
	// ToolID is the tool, or an MMU slot such as "0.1".
	ToolID       string `json:"tool_id"`
	MaterialName string `json:"material_name,omitempty"`
	BrandName    string `json:"brand_name,omitempty"`
	Type         string `json:"type,omitempty"`
	ColorRGBA    string `json:"color_rgba,omitempty"`
	// SpoolID is nil when no spool is on the tool.
	SpoolID   *int64   `json:"spool_id,omitempty"`
	Remaining *float64 `json:"remaining_weight_g,omitempty"`
	Full      *float64 `json:"full_weight_g,omitempty"`
}

// PrinterTools returns the tools of one printer (GET /printers/tools, every
// page).
func (m Materials) PrinterTools(ctx context.Context, deviceID string) ([]PrinterTool, error) {
	var tools []PrinterTool

	offset := 0
	for range maxPages {
		var rows struct {
			Tools []PrinterTool `json:"tools"`
			Next  *int          `json:"next"`
		}
		if err := m.get(ctx, "/printers/tools", page(offset), &rows); err != nil {
			return nil, err
		}

		for _, t := range rows.Tools {
			if t.DeviceID == deviceID {
				tools = append(tools, t)
			}
		}

		if rows.Next == nil || *rows.Next <= offset {
			return tools, nil
		}

		offset = *rows.Next
	}

	return tools, nil
}

// Tools returns the tools of one printer, as the bridge reads them.
func (m Materials) Tools(ctx context.Context, deviceID string) ([]bridge.Tool, error) {
	rows, err := m.PrinterTools(ctx, deviceID)
	if err != nil {
		return nil, err
	}

	tools := make([]bridge.Tool, 0, len(rows))
	for _, t := range rows {
		tool := bridge.Tool{DeviceID: t.DeviceID, ToolID: t.ToolID, SpoolID: t.SpoolID}
		if t.Remaining != nil {
			tool.Remaining = *t.Remaining
		}

		tools = append(tools, tool)
	}

	return tools, nil
}

// Spools returns every spool (GET /spools, every page).
func (m Materials) Spools(ctx context.Context) ([]bridge.MaterialsSpool, error) {
	var spools []bridge.MaterialsSpool

	offset := 0
	for range maxPages {
		var rows struct {
			Spools []bridge.MaterialsSpool `json:"spools"`
			Next   *int                    `json:"next"`
		}
		if err := m.get(ctx, "/spools", page(offset), &rows); err != nil {
			return nil, err
		}

		spools = append(spools, rows.Spools...)

		if rows.Next == nil || *rows.Next <= offset {
			return spools, nil
		}

		offset = *rows.Next
	}

	return spools, nil
}

// Spool returns one spool. Materials has no route for one by id, so it walks
// the list.
func (m Materials) Spool(ctx context.Context, id int64) (bridge.MaterialsSpool, error) {
	spools, err := m.Spools(ctx)
	if err != nil {
		return bridge.MaterialsSpool{}, err
	}

	for _, s := range spools {
		if s.ID == id {
			return s, nil
		}
	}

	return bridge.MaterialsSpool{}, bridgekit.ErrNotFound
}
