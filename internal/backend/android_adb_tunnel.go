package backend

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// ADBTunneler gives the address where a session's device listens for adb, so a developer's own adb client can reach
// it through Graftdeck (Android Studio, `adb reverse`, an existing Appium or Maestro suite).
type ADBTunneler interface {
	ADBEndpoint(ctx context.Context, d Device) (string, error)
}

// ADBEndpoint is the device's adbd address as the engine host reaches it. It goes through transport, so the session's
// lease is checked (the call carries the session, WithLeaseSession) and the device must answer.
func (a *Android) ADBEndpoint(ctx context.Context, d Device) (string, error) {
	if _, err := a.transport(ctx, d); err != nil {
		return "", err
	}
	serial, ok := a.addresses.Load(d.ID)
	if !ok {
		return "", errors.New("Android session device has no ADB address")
	}
	return adbTCPAddress(serial.(string))
}

// adbTCPAddress turns an adb serial into the TCP address of the device's adbd: Cuttlefish's `host:port` (its adb_host
// 0.0.0.0 is this host), and the Emulator's `emulator-<console port>`, whose adb port is the console port plus one.
func adbTCPAddress(serial string) (string, error) {
	if console, ok := strings.CutPrefix(serial, "emulator-"); ok {
		n, err := strconv.Atoi(console)
		if err != nil || n < 1 || n >= 65535 {
			return "", fmt.Errorf("invalid Emulator serial %q", serial)
		}
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(n+1)), nil
	}
	host, port, err := net.SplitHostPort(serial)
	if err != nil {
		return "", fmt.Errorf("invalid ADB address %q", serial)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid ADB port in %q", serial)
	}
	switch host {
	case "", "0.0.0.0", "localhost", "::":
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), nil
}
