package connect

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// ToolLister reads one printer's tools from Materials for the person asking.
type ToolLister interface {
	PrinterTools(ctx context.Context, principal, deviceID string) ([]PrinterTool, error)
}

// ToolRow is one printer tool with the spoolbook spool its spool is linked
// to, for the printer's section.
type ToolRow struct {
	PrinterTool
	Link *spoolbook.Spool `json:"link,omitempty"`
	// LinkMovedTo is where the linked spool is now, when a merge or rename in
	// spoolbook retired the path the link names.
	LinkMovedTo string `json:"link_moved_to,omitempty"`
	// Page is the linked spool's page in spoolbook (where it is now), while a
	// library is set up.
	Page string `json:"page,omitempty"`
}

// printerTools answers GET /printers/{device_id}/tools: each tool of one
// printer, its spool and that spool's link. It reads no library: a moved
// link is known from the last read the Spools page made, and spoolbook's
// spool page follows a move by itself when it isn't.
func (rt *Routes) printerTools(w http.ResponseWriter, r *http.Request) {
	if rt.Tools == nil {
		refuse(w, http.StatusServiceUnavailable, "materials", "Can't read Materials' tools. Start Materials, then try again.")
		return
	}

	tools, err := rt.Tools.PrinterTools(r.Context(), routesapi.PrincipalOf(r), r.PathValue("device_id"))
	if err != nil {
		refuse(w, http.StatusBadGateway, "materials", "Can't read Materials' tools. Start Materials, then try again.")
		return
	}

	moves := rt.movesNow()
	pager := rt.spoolPager()

	rows := make([]ToolRow, 0, len(tools))
	for _, tool := range tools {
		row := ToolRow{PrinterTool: tool}
		if tool.SpoolID != nil {
			row.Link = rt.linkSpool(r.Context(), *tool.SpoolID)
		}

		if row.Link != nil {
			row.LinkMovedTo = moves[row.Link.String()]
			now := *row.Link
			if moved, ok := spoolAt(row.LinkMovedTo); ok {
				now = moved
			}

			if pager != nil {
				row.Page = pager.SpoolPage(now)
			}
		}

		rows = append(rows, row)
	}

	sort.SliceStable(rows, func(i, j int) bool { return toolBefore(rows[i].ToolID, rows[j].ToolID) })

	answer(w, http.StatusOK, map[string]any{"tools": rows})
}

// linkSpool is the spoolbook spool a Materials spool is linked to, nil for
// none.
func (rt *Routes) linkSpool(ctx context.Context, materialsSpool int64) *spoolbook.Spool {
	link := rt.linkOf(ctx, materialsSpool)
	if link == nil {
		return nil
	}

	return &link.Spool
}

// spoolPager is what makes spoolbook addresses, nil while no library is set
// up.
func (rt *Routes) spoolPager() LibraryReader {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	return rt.lib.reader
}

// spoolAt reads a spool path, "<brand>/<filament>/<spool>".
func spoolAt(path string) (spoolbook.Spool, bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 3 {
		return spoolbook.Spool{}, false
	}

	s := spoolbook.Spool{Brand: parts[0], Filament: parts[1], Spool: parts[2]}

	return s, s.Validate() == nil
}

// toolBefore orders tool ids by head, then slot: "0", "0.1", "0.2", "1",
// "10".
func toolBefore(a, b string) bool {
	an, bn := toolNumbers(a), toolNumbers(b)
	for i := range min(len(an), len(bn)) {
		if an[i] != bn[i] {
			return an[i] < bn[i]
		}
	}

	if len(an) != len(bn) {
		return len(an) < len(bn)
	}

	return a < b
}

// toolNumbers reads "1.2" as [1 2]; a part that isn't a number reads as -1.
func toolNumbers(id string) []int {
	parts := strings.Split(id, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			n = -1
		}

		out[i] = n
	}

	return out
}
