//go:build linux
// +build linux

package main

import (
	"encoding/hex"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/loopkit/libre3sim/libre3"
	"github.com/paypal/gatt"
	"github.com/paypal/gatt/linux/cmd"
)

// The Bluetooth transport: the sensor on a Linux Bluetooth adapter (a
// Raspberry Pi), for a real phone or watch. It is g7sim's adapter transport
// with the Libre 3's GATT table and advertising.
//
// What it models, as the Simulator transport does: the sensor advertises
// whenever it is reachable and not connected, and holds one link. The adapter
// is opened for one connection, so the controller stops advertising while the
// link is up and a second central cannot connect. Whether a real Libre 3
// admits a second central is not known here; this follows the client code.
//
// The advertisement is the data service in the advertising packet and the BLE
// address, as the local name, in the scan response: the two do not fit one
// packet. How a real sensor splits them has not been captured.

const advertisingInterval = 200 * time.Millisecond

type Radio struct {
	sensor *libre3.Sensor
	device gatt.Device

	mu          sync.Mutex
	link        *bleLink
	advertising bool
}

func NewRadio(sensor *libre3.Sensor) (*Radio, error) {
	interval := uint16(advertisingInterval / (625 * time.Microsecond))
	d, err := gatt.NewDevice(
		gatt.LnxMaxConnections(1),
		gatt.LnxDeviceID(adapterID(), true),
		gatt.LnxSetAdvertisingParameters(&cmd.LESetAdvertisingParameters{
			AdvertisingIntervalMin: interval,
			AdvertisingIntervalMax: interval,
			AdvertisingType:        0x00, // connectable undirected
			OwnAddressType:         0x01, // random
			AdvertisingChannelMap:  0x7,
		}),
	)
	if err != nil {
		return nil, err
	}
	name := sensor.AdvertisedName()
	addr, err := adapterAddress(name)
	if err != nil {
		return nil, err
	}
	if err := d.Option(gatt.LnxSendHCIRawCommand(&cmd.LESetRandomAddress{RandomAddress: addr}, nil)); err != nil {
		return nil, err
	}
	log.Printf("sensor address %02X:%02X:%02X:%02X:%02X:%02X, advertised as %s", addr[0], addr[1], addr[2], addr[3], addr[4], addr[5], name)

	r := &Radio{sensor: sensor, device: d}
	d.Handle(
		gatt.CentralConnected(r.connected),
		gatt.CentralDisconnected(r.disconnected),
	)
	ready := make(chan struct{})
	err = d.Init(func(d gatt.Device, s gatt.State) {
		log.Printf("adapter %s", s)
		if s == gatt.StatePoweredOn {
			r.addServices()
			close(ready)
		}
	})
	if err != nil {
		return nil, err
	}
	<-ready
	return r, nil
}

func (r *Radio) addServices() {
	gap := gatt.NewService(gatt.UUID16(0x1800))
	gap.AddCharacteristic(gatt.UUID16(0x2A00)).SetValue([]byte(r.sensor.AdvertisedName()))
	gap.AddCharacteristic(gatt.UUID16(0x2A01)).SetValue([]byte{0, 0})
	services := []*gatt.Service{gap}

	for _, sv := range simServices {
		s := gatt.NewService(gatt.MustParseUUID(sv.uuid))
		for _, gc := range sv.chars {
			c := gc.char
			ch := s.AddCharacteristic(gatt.MustParseUUID(gc.uuid))
			if gc.props&propWrite != 0 {
				ch.HandleWriteFunc(func(req gatt.Request, data []byte) byte {
					if l := r.linkFor(req.Central); l != nil {
						log.Printf("%s %s <- %s", l.addr, c, hex.EncodeToString(data))
						l.handler.Write(c, data)
					}
					return 0
				})
			}
			if gc.props&propRead != 0 {
				ch.HandleReadFunc(func(rsp gatt.ResponseWriter, req *gatt.ReadRequest) {
					r.read(rsp, req, c)
				})
			}
			if gc.props&propNotify != 0 {
				ch.HandleNotifyFunc(func(req gatt.Request, n gatt.Notifier) {
					r.subscribed(req.Central, c, n)
				})
			}
		}
		services = append(services, s)
	}

	for _, svc := range services {
		if err := r.device.AddService(svc); err != nil {
			log.Fatalf("adding service %s: %v", svc.UUID(), err)
		}
	}
}

func (r *Radio) linkFor(c gatt.Central) *bleLink {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.link != nil && r.link.central == c {
		return r.link
	}
	return nil
}

// read asks the handler, which answers through the link's Respond.
func (r *Radio) read(rsp gatt.ResponseWriter, req *gatt.ReadRequest, c libre3.Char) {
	l := r.linkFor(req.Central)
	if l == nil {
		rsp.SetStatus(gatt.StatusUnexpectedError)
		return
	}
	b, ok := l.read(c, readTimeout)
	if !ok {
		rsp.SetStatus(gatt.StatusUnexpectedError)
		return
	}
	if req.Offset < len(b) {
		rsp.Write(b[req.Offset:])
	}
}

// subscribed runs for the life of one subscription.
func (r *Radio) subscribed(central gatt.Central, c libre3.Char, n gatt.Notifier) {
	if l := r.linkFor(central); l != nil {
		l.subscription(c, n)
	}
}

func (r *Radio) connected(c gatt.Central) {
	addr := strings.ToUpper(c.ID())
	now := time.Now()
	r.mu.Lock()
	busy := r.link != nil
	r.mu.Unlock()
	// The adapter may complete a connect that raced the end of advertising
	// (an outage staged a moment ago, or the sensor just shut down).
	if busy || !r.sensor.Advertising(now) {
		log.Printf("%s connected while the sensor was not advertising; dropping it", addr)
		c.Close()
		return
	}
	l := newBLELink(addr, c.Close)
	l.central = c
	r.mu.Lock()
	r.link = l
	r.mu.Unlock()
	r.sensor.LinkOpened()
	log.Printf("%s connected", addr)
	l.handler = libre3.NewHandler(r.sensor, l)
}

func (r *Radio) disconnected(c gatt.Central) {
	r.mu.Lock()
	l := r.link
	if l == nil || l.central != c {
		r.mu.Unlock()
		return
	}
	r.link = nil
	r.mu.Unlock()

	log.Printf("%s disconnected", l.addr)
	l.ended()
	r.sensor.LinkClosed()
}

// Disconnect is the sensor dropping the link, as it does when the phone
// walks out of range for a moment.
func (r *Radio) Disconnect() bool {
	r.mu.Lock()
	l := r.link
	r.mu.Unlock()
	if l == nil {
		return false
	}
	l.Close()
	return true
}

// ForceQuit means nothing here: the phone's own iOS holds or drops what a
// terminated app left lodged.
func (r *Radio) ForceQuit() {
	log.Printf("force-quit: nothing to do on a Bluetooth adapter; swipe the app away on the device")
}

// Stop releases the adapter, closing the link. gatt.Device does not declare
// Stop, but the Linux device has it.
func (r *Radio) Stop() {
	d, ok := r.device.(interface{ Stop() error })
	if !ok {
		log.Printf("stopping adapter: not supported")
		return
	}
	if err := d.Stop(); err != nil {
		log.Printf("stopping adapter: %v", err)
	}
}

// Run drives the advertiser from the sensor's state and ends a link the
// sensor can no longer hold (a staged outage).
func (r *Radio) Run() {
	name := r.sensor.AdvertisedName()
	services := []gatt.UUID{gatt.MustParseUUID(dataServiceUUID)}
	for now := range time.Tick(100 * time.Millisecond) {
		r.sensor.Tick(now)
		advertising := r.sensor.Advertising(now)

		r.mu.Lock()
		changed := advertising != r.advertising
		r.advertising = advertising
		r.mu.Unlock()
		if !changed {
			continue
		}

		var err error
		if advertising {
			err = r.device.AdvertiseNameAndServices(name, services)
		} else {
			err = r.device.StopAdvertising()
		}
		log.Printf("advertising %v", advertising)
		if err != nil {
			log.Printf("advertising %v: %v", advertising, err)
		}
	}
}

// adapterID is the HCI index in LIBRE3SIM_HCI, or -1 for the first free
// adapter. Pin it when another emulator shares the machine: the first-free
// search resets an adapter that is already up, which can be the other
// emulator's.
func adapterID() int {
	if n, err := strconv.Atoi(os.Getenv("LIBRE3SIM_HCI")); err == nil {
		return n
	}
	return -1
}
