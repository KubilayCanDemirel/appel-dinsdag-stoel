package main

// Verbinding met de iPhone via de kabel. Op Windows doet de Apple-driver (die bij iTunes hoort) het werk;
// die luistert op 127.0.0.1:27015 en zet een verbinding door naar een poort op de telefoon.

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type device struct {
	ID     int    `json:"-"`
	Serial string `json:"serial"`
	Type   string `json:"-"`
}

var errDriver = errors.New("De Apple-driver draait niet. Installeer iTunes van apple.com (niet uit de Microsoft Store) en open het een keer.")

func muxDial() (net.Conn, error) {
	network, addr := "unix", "/var/run/usbmuxd"
	if runtime.GOOS == "windows" {
		network, addr = "tcp", "127.0.0.1:27015"
	}
	if v := os.Getenv("USBMUXD_SOCKET_ADDRESS"); v != "" {
		network, addr = "tcp", v
		if rest, ok := strings.CutPrefix(v, "UNIX:"); ok {
			network, addr = "unix", rest
		}
	}
	c, err := net.DialTimeout(network, addr, 3*time.Second)
	if err != nil {
		return nil, errDriver
	}
	return c, nil
}

func muxCall(c net.Conn, fields string) (map[string]any, error) {
	body := `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict>` +
		`<key>ClientVersionString</key><string>iphone-werkpaard</string><key>ProgName</key><string>iphone-werkpaard</string><key>kLibUSBMuxVersion</key><integer>3</integer>` + fields + `</dict></plist>`
	h := make([]byte, 16)
	binary.LittleEndian.PutUint32(h[0:], uint32(16+len(body)))
	binary.LittleEndian.PutUint32(h[4:], 1)
	binary.LittleEndian.PutUint32(h[8:], 8)
	binary.LittleEndian.PutUint32(h[12:], 1)
	c.SetDeadline(time.Now().Add(10 * time.Second))
	defer c.SetDeadline(time.Time{})
	if _, err := c.Write(append(h, body...)); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(c, h); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(h)
	if n < 16 || n > 1<<20 {
		return nil, errors.New("onverwacht antwoord van de Apple-driver")
	}
	b := make([]byte, n-16)
	if _, err := io.ReadFull(c, b); err != nil {
		return nil, err
	}
	v, err := parsePlist(b)
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	return m, nil
}

func devices() ([]device, error) {
	c, err := muxDial()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	m, err := muxCall(c, "<key>MessageType</key><string>ListDevices</string>")
	if err != nil {
		return nil, err
	}
	var out []device
	list, _ := m["DeviceList"].([]any)
	for _, x := range list {
		e, _ := x.(map[string]any)
		p, _ := e["Properties"].(map[string]any)
		id, _ := e["DeviceID"].(int)
		s, _ := p["SerialNumber"].(string)
		t, _ := p["ConnectionType"].(string)
		if t == "USB" { // alleen de kabel, niet wifi-synchronisatie
			out = append(out, device{id, s, t})
		}
	}
	return out, nil
}

// phoneDial maakt een verbinding met een poort op de telefoon zelf.
func phoneDial(port int) (net.Conn, error) {
	ds, err := devices()
	if err != nil {
		return nil, err
	}
	if len(ds) == 0 {
		return nil, errors.New("Geen iPhone gevonden. Sluit hem aan met de kabel, ontgrendel hem en tik op Vertrouw.")
	}
	c, err := muxDial()
	if err != nil {
		return nil, err
	}
	swapped := (port&0xff)<<8 | port>>8 // de poort hoort in netwerkvolgorde
	m, err := muxCall(c, fmt.Sprintf("<key>MessageType</key><string>Connect</string><key>DeviceID</key><integer>%d</integer><key>PortNumber</key><integer>%d</integer>", ds[0].ID, swapped))
	if err != nil {
		c.Close()
		return nil, err
	}
	if n, _ := m["Number"].(int); n != 0 {
		c.Close()
		if n == 3 {
			return nil, errApp
		}
		return nil, fmt.Errorf("De Apple-driver weigerde de verbinding (code %d).", n)
	}
	return c, nil
}

var errApp = errors.New("De iPhone is verbonden, maar de Werkpaard-app is niet open. Ontgrendel de telefoon en open de app.")

// parsePlist leest het kleine stukje van het plist-formaat dat de driver gebruikt.
func parsePlist(b []byte) (any, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	var value func(xml.StartElement) (any, error)
	value = func(s xml.StartElement) (any, error) {
		switch s.Name.Local {
		case "dict", "array":
			m, a, key := map[string]any{}, []any{}, ""
			for {
				t, err := d.Token()
				if err != nil {
					return nil, err
				}
				switch t := t.(type) {
				case xml.StartElement:
					if t.Name.Local == "key" {
						if err := d.DecodeElement(&key, &t); err != nil {
							return nil, err
						}
						continue
					}
					v, err := value(t)
					if err != nil {
						return nil, err
					}
					if s.Name.Local == "dict" {
						m[key] = v
					} else {
						a = append(a, v)
					}
				case xml.EndElement:
					if s.Name.Local == "dict" {
						return m, nil
					}
					return a, nil
				}
			}
		case "true", "false":
			return s.Name.Local == "true", d.Skip()
		default:
			var t string
			if err := d.DecodeElement(&t, &s); err != nil {
				return nil, err
			}
			if s.Name.Local == "integer" {
				return strconv.Atoi(strings.TrimSpace(t))
			}
			return t, nil
		}
	}
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		if s, ok := t.(xml.StartElement); ok && s.Name.Local != "plist" {
			return value(s)
		}
	}
}
