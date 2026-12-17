package models

import (
	"fmt"
	"strings"
)

const (
	// VehicleSerialMinLength and VehicleSerialMaxLength bound the serial number typed by
	// the citizen (same limits as the Superapp form).
	VehicleSerialMinLength = 4
	VehicleSerialMaxLength = 40
)

// ValidateVehicleSerialNumber checks a serial number as the Superapp form does: after
// trimming, 4 to 40 characters, only ASCII letters, digits and hyphen.
func ValidateVehicleSerialNumber(serial string) error {
	serial = strings.TrimSpace(serial)
	if len(serial) < VehicleSerialMinLength {
		return fmt.Errorf("serial_number must have at least %d characters", VehicleSerialMinLength)
	}
	if len(serial) > VehicleSerialMaxLength {
		return fmt.Errorf("serial_number must have at most %d characters", VehicleSerialMaxLength)
	}
	for _, r := range serial {
		if !isASCIILetterOrDigit(r) && r != '-' {
			return fmt.Errorf("serial_number must contain only letters, digits and hyphen")
		}
	}
	if NormalizeVehicleSerialNumber(serial) == "" {
		return fmt.Errorf("serial_number must contain letters or digits")
	}
	return nil
}

// NormalizeVehicleSerialNumber is the comparison form of a serial number: upper case
// and only A-Z and 0-9, so " ab-123 ", "AB-123" and "AB123" are the same equipment.
// Look-alike characters (O and 0, I and 1) are NOT merged: that would raise false alarms.
func NormalizeVehicleSerialNumber(serial string) string {
	var b strings.Builder
	b.Grow(len(serial))
	for _, r := range strings.ToUpper(serial) {
		if isASCIILetterOrDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isASCIILetterOrDigit(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}
