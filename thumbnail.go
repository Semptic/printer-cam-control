package main

// thumbMaxRise is how far (mm) Z may climb between two timelapse frames while still printing.
// Layers and z-hops stay far below it; the bed drop in the end G-code is far above.
const thumbMaxRise = 5.0

// thumbPicker decides which frames of a recording show the print, so that the thumbnail ends up as
// the last view of the object before the bed moves away. It is pure (no I/O).
type thumbPicker struct {
	z      float64 // Z of the last accepted frame
	seen   bool
	missed int // frames since then without a Z reading; each one widens the allowance
}

// accept reports whether the frame taken at this printer status should become the thumbnail.
func (t *thumbPicker) accept(st PrinterStatus) bool {
	z := st.Telemetry.Z
	if z == nil {
		t.missed++
		return false
	}
	limit := t.z + thumbMaxRise*float64(t.missed+1)
	t.missed = 0 // the printer answered: a long pause must not widen the allowance
	if st.State != "PRINTING" || (t.seen && *z > limit) {
		return false
	}
	t.z, t.seen = *z, true
	return true
}
