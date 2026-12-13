package config

import (
	"strings"
	"testing"
)

const physicalModels = `"models":{"Pixel 8":"","Galaxy S24":""},"default_model":"Pixel 8"`

func TestAndroidPhysicalPhones(t *testing.T) {
	c, err := Parse([]byte(`{"backend":{"kind":"android","android":{"engine":"physical",` + physicalModels + `,"phones":[
		{"serial":"35221FDH2000AB","model":"Pixel 8","organization":"o_a1b2c3d4e5f6"},
		{"serial":"192.168.1.20:5555","serialno":"R5CT1234567","model":"Galaxy S24","organization":"o_0f0e0d0c0b0a"}]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Backend.Android
	if !a.IsPhysical() || len(a.Phones) != 2 || a.Phones[0].PhoneSerialNo() != "35221FDH2000AB" || a.Phones[1].PhoneSerialNo() != "R5CT1234567" {
		t.Fatalf("phones: %+v", a.Phones)
	}
}

func TestAndroidPhysicalRejectsUnsafePhones(t *testing.T) {
	for name, tc := range map[string]struct{ phones, want string }{
		"no organization":    {`{"serial":"A1","model":"Pixel 8"}`, "phones[0].organization is required"},
		"blank organization": {`{"serial":"A1","model":"Pixel 8","organization":" "}`, "phones[0].organization is required"},
		"repeated serial": {`{"serial":"A1","model":"Pixel 8","organization":"o_1"},{"serial":"A1","model":"Galaxy S24","organization":"o_2"}`,
			`phones[1].serial repeats "A1"`},
		// one phone under its USB serial and its Wi-Fi address (same ro.serialno) would be leased twice
		"phone by USB and Wi-Fi": {`{"serial":"R5CT1234567","model":"Pixel 8","organization":"o_1"},{"serial":"10.0.0.5:5555","serialno":"R5CT1234567","model":"Pixel 8","organization":"o_2"}`,
			`phones[1].serialno is phones[0]'s ro.serialno "R5CT1234567"`},
		"phone by Wi-Fi and USB": {`{"serial":"10.0.0.5:5555","serialno":"R5CT1234567","model":"Pixel 8","organization":"o_1"},{"serial":"R5CT1234567","model":"Pixel 8","organization":"o_2"}`,
			`phones[1].serialno is phones[0]'s ro.serialno "R5CT1234567"`},
		"phone by two addresses": {`{"serial":"10.0.0.5:5555","serialno":"R5CT1","model":"Pixel 8","organization":"o_1"},{"serial":"adb-R5CT1-x._adb-tls-connect._tcp","serialno":"R5CT1","model":"Pixel 8","organization":"o_1"}`,
			`phones[1].serialno is phones[0]'s ro.serialno "R5CT1"`},
		"unknown model":       {`{"serial":"A1","model":"iPhone","organization":"o_1"}`, "phones[0].model must name a model"},
		"shell in serial":     {`{"serial":"A1;reboot","model":"Pixel 8","organization":"o_1"}`, "phones[0].serial must be an adb serial"},
		"wifi needs serialno": {`{"serial":"10.0.0.5:5555","model":"Pixel 8","organization":"o_1"}`, "phones[0].serialno is required"},
		"no phones":           {``, "backend.android.phones must list at least one phone"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(`{"backend":{"kind":"android","android":{"engine":"physical",` + physicalModels + `,"phones":[` + tc.phones + `]}}}`))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
	// nothing is booted ahead for a phone
	_, err := Parse([]byte(`{"backend":{"kind":"android","android":{"engine":"physical",` + physicalModels + `,"pool":{"size":1},
		"phones":[{"serial":"A1","model":"Pixel 8","organization":"o_1"}]}}}`))
	if err == nil || !strings.Contains(err.Error(), "pool.size must be 0 for physical phones") {
		t.Fatalf("pool with phones: %v", err)
	}
}
