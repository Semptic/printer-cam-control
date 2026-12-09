package main

import (
	"context"
	"errors"
)

// Engine is what Camera needs from Docker (satisfied by *Docker).
type Engine interface {
	Running(ctx context.Context, name string) (bool, error)
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
}

// Camera is the set of containers that make up the camera stack. The first
// container is the capture process (ustreamer); the rest depend on it.
type Camera struct {
	engine     Engine
	containers []string
}

func NewCamera(e Engine, containers []string) *Camera {
	return &Camera{engine: e, containers: containers}
}

// Running reports whether the capture container (the first one) runs.
func (c *Camera) Running(ctx context.Context) (bool, error) {
	if len(c.containers) == 0 {
		return false, errors.New("no containers configured")
	}
	return c.engine.Running(ctx, c.containers[0])
}

// Set starts (capture first) or stops (dependents first) the whole stack.
func (c *Camera) Set(ctx context.Context, on bool) error {
	var errs []error
	if on {
		for _, n := range c.containers {
			errs = append(errs, c.engine.Start(ctx, n))
		}
	} else {
		for i := len(c.containers) - 1; i >= 0; i-- {
			errs = append(errs, c.engine.Stop(ctx, c.containers[i]))
		}
	}
	return errors.Join(errs...)
}
