package main

// radio is how the sensor reaches a phone or a watch: a Bluetooth adapter
// (ble.go, Linux) or ImpossiBLE's socket for an app in the iOS Simulator
// (impossible.go).
type radio interface {
	Run()
	Stop()
	// Disconnect is the sensor dropping its link; false when there is none.
	Disconnect() bool
	// ForceQuit is the user swiping the app away. Only the Simulator
	// transport stands in for iOS; on a Bluetooth adapter iOS is real.
	ForceQuit()
}
