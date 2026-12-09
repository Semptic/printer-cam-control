package main

import "time"

// Auto is the state machine that decides whether the camera should run.
// It is pure (no I/O) so it can be tested without a printer or Docker.
type Auto struct {
	Enabled    bool   // follow the printer
	Override   string // "", "start" or "stop": a manual choice, kept until the printer changes between active and idle
	idleSince  time.Time
	lastKnown  bool
	lastActive bool
}

// Observation is one look at the printer and the camera.
type Observation struct {
	Known   bool // the printer state could be read
	Active  bool // printing, paused, preparing ...
	Running bool // the camera stack runs
	Offline bool // the printer does not answer at all (powered off): nothing to watch
	Now     time.Time
}

// Decide returns "start", "stop" or "" and updates the internal timers.
func (a *Auto) Decide(o Observation, grace time.Duration) string {
	if !o.Known {
		return "" // never touch the camera on a printer error
	}
	if a.lastKnown && o.Active != a.lastActive {
		a.Override = ""
	}
	a.lastKnown, a.lastActive = true, o.Active
	if o.Active {
		a.idleSince = time.Time{}
	} else if a.idleSince.IsZero() {
		a.idleSince = o.Now
	}
	if !a.Enabled || a.Override != "" {
		return ""
	}
	switch {
	case o.Offline && o.Running:
		return "stop" // no grace period: a powered-off printer has nothing to show
	case o.Active && !o.Running:
		return "start"
	case !o.Active && o.Running && o.Now.Sub(a.idleSince) >= grace:
		return "stop"
	}
	return ""
}

// StopsIn is the time until auto stops a running camera, or false when no stop is pending.
func (a *Auto) StopsIn(o Observation, grace time.Duration) (time.Duration, bool) {
	if !o.Known || !a.Enabled || a.Override != "" || o.Active || o.Offline || !o.Running || a.idleSince.IsZero() {
		return 0, false
	}
	left := grace - o.Now.Sub(a.idleSince)
	if left < 0 {
		left = 0
	}
	return left, true
}
