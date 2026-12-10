//go:build !linux
// +build !linux

package main

import (
	"errors"

	"github.com/loopkit/libre3sim/libre3"
)

func NewRadio(sensor *libre3.Sensor) (*Radio, error) {
	return nil, errors.New("the Bluetooth transport needs Linux; use -transport impossible for the iOS Simulator")
}

type Radio struct{}

func (r *Radio) Run()             {}
func (r *Radio) Stop()            {}
func (r *Radio) Disconnect() bool { return false }
func (r *Radio) ForceQuit()       {}
