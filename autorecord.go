package main

import "time"

// AutoRecord decides when to start and stop a recording so that it follows the printer, like
// Auto does for the camera. Auto-stream uses it too, with "recording" meaning "streaming". It is pure (no I/O) so it can be tested without a printer.
type AutoRecord struct {
	Enabled    bool // follow the printer
	Suppressed bool // the user stopped an auto recording during this print: no restart until the printer changes state

	idleSince  time.Time
	lastKnown  bool
	lastActive bool
}

// RecObs is one look at the printer and the recorder.
type RecObs struct {
	Known         bool // the printer state could be read
	Active        bool // printing, paused, preparing ...
	Offline       bool // the printer does not answer
	CameraRunning bool
	Recording     bool
	RecAuto       bool // the running recording was started by auto mode
	Now           time.Time
}

// Decide returns "start", "stop" or "". tail is how long a recording continues after a print ends,
// so that the finished object is on video.
func (a *AutoRecord) Decide(o RecObs, tail time.Duration) string {
	if !o.Known {
		return ""
	}
	if a.lastKnown && o.Active != a.lastActive {
		a.Suppressed = false
	}
	a.lastKnown, a.lastActive = true, o.Active
	if o.Active {
		a.idleSince = time.Time{}
	} else if a.idleSince.IsZero() {
		a.idleSince = o.Now
	}
	if o.Recording {
		// Manual recordings end by hand (or when the camera stops and the snapshots fail).
		if o.RecAuto && a.Enabled && (o.Offline || (!o.Active && o.Now.Sub(a.idleSince) >= tail)) {
			return "stop"
		}
		return ""
	}
	if a.Enabled && !a.Suppressed && o.Active && o.CameraRunning {
		return "start"
	}
	return ""
}
