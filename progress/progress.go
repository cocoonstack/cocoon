// Package progress defines the tracker and the events of image pulls and imports.
package progress

const (
	PhasePull Phase = iota
	PhaseLayer
	PhaseDownload
	PhaseConvert
	PhaseCommit
	PhaseDone
)

// Nop is a no-op tracker for callers that don't need progress reporting.
var Nop Tracker = func(Event) {}

// Phase is a stage of an image pull or import.
type Phase int

// Event is one progress update; OCI fills Index, Total and Digest, cloudimg the byte counts.
type Event struct {
	Phase      Phase
	Index      int // layer index (0-based); -1 for non-layer phases
	Total      int
	Digest     string // short digest hex (first 12 chars) for layer events
	BytesTotal int64  // 0 or less if unknown
	BytesDone  int64  // bytes downloaded so far (download phase only)
}

// Tracker receives progress events during image operations; implementations must be safe for concurrent use.
type Tracker func(Event)

func (f Tracker) OnEvent(e Event) { f(e) }
