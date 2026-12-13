package config

import (
	"fmt"
	"regexp"
)

// AndroidPhysicalEngine runs sessions on phones attached to the engine host over USB or paired Wi-Fi adb.
const AndroidPhysicalEngine = "physical"

// AndroidPhone is one physical phone. A phone cannot be reset like a virtual device (its accounts, files and other
// apps stay), so it belongs to exactly one organization and is only ever leased to that organization's sessions.
type AndroidPhone struct {
	Serial string `json:"serial"` // adb's serial: the USB serial, or host:port (or the mDNS name) of a paired Wi-Fi phone
	// SerialNo is the phone's own ro.serialno, checked on every new ADB transport so a Wi-Fi address that moved to
	// another phone (DHCP) never reaches it. It defaults to Serial, which is what adb lists for a USB phone.
	SerialNo     string `json:"serialno"`
	Model        string `json:"model"`        // a model name from backend.android.models
	Organization string `json:"organization"` // the ID of the one organization whose sessions may lease it
}

// adb serials: USB serials are letters and digits; a Wi-Fi phone is host:port or adb's mDNS service name
// (adb-<serial>-<id>._adb-tls-connect._tcp).
var androidPhoneSerial = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
var androidUSBSerial = regexp.MustCompile(`^[A-Za-z0-9]+$`)
var androidOrganizationID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func (a Android) IsPhysical() bool { return a.Engine == AndroidPhysicalEngine }

// PhoneSerialNo is the ro.serialno the phone must report.
func (p AndroidPhone) PhoneSerialNo() string {
	if p.SerialNo != "" {
		return p.SerialNo
	}
	return p.Serial
}

func (a Android) androidPhysicalValidate(add func(string, string)) {
	serials := map[string]bool{}
	// A phone that adb reaches both over USB and over Wi-Fi has two adb serials but one ro.serialno: listed under each,
	// it would be leased twice (to two organizations, if they differ). The phone is its ro.serialno.
	phones := map[string]int{}
	for i, p := range a.Phones {
		key := fmt.Sprintf("phones[%d].", i)
		if !androidPhoneSerial.MatchString(p.Serial) {
			add(key+"serial", "must be an adb serial (letters, digits, . _ : -)")
		} else if serials[p.Serial] {
			add(key+"serial", fmt.Sprintf("repeats %q: a phone is configured once", p.Serial))
		}
		serials[p.Serial] = true
		switch {
		case p.SerialNo == "" && !androidUSBSerial.MatchString(p.Serial):
			add(key+"serialno", "is required for a Wi-Fi phone: the phone's ro.serialno (adb -s <serial> shell getprop ro.serialno)")
		case p.SerialNo != "" && !androidPhoneSerial.MatchString(p.SerialNo):
			add(key+"serialno", "must be the phone's ro.serialno (letters, digits, . _ : -)")
		default:
			if j, ok := phones[p.PhoneSerialNo()]; ok {
				add(key+"serialno", fmt.Sprintf("is phones[%d]'s ro.serialno %q (a serialno defaults to the serial): a phone is configured once, under one adb serial", j, p.PhoneSerialNo()))
			} else {
				phones[p.PhoneSerialNo()] = i
			}
		}
		if _, ok := a.Models[p.Model]; !ok {
			add(key+"model", "must name a model from models")
		}
		if !androidOrganizationID.MatchString(p.Organization) {
			add(key+"organization", "is required: the ID of the one organization whose sessions may use the phone")
		}
	}
	if !a.IsPhysical() {
		return
	}
	if len(a.Phones) == 0 {
		add("phones", "must list at least one phone for the physical engine")
	}
	// A phone is never prepared ahead for a session: it is leased as it is, and nothing boots or resets it.
	if a.Pool.Size != 0 {
		add("pool.size", "must be 0 for physical phones")
	}
}
