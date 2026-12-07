package bridgekit

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// PrintID is the print's id in spoolbook: one per printer, job, start and
// tool, so a retry or a replay is the same print, and a job id a printer
// reuses after a reset is not.
func PrintID(deviceID, jobID string, started time.Time, toolID string) string {
	stamp := ""
	if !started.IsZero() {
		stamp = started.UTC().Format(time.RFC3339Nano)
	}

	sum := sha256.Sum256([]byte(deviceID + "\x00" + jobID + "\x00" + stamp + "\x00" + toolID))

	return hex.EncodeToString(sum[:])
}
