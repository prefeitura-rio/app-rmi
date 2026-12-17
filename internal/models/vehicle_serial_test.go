package models

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeVehicleSerialNumber(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"AB-123", "AB123"},
		{" ab-123 ", "AB123"},
		{"ab123", "AB123"},
		{"A-B-1-2-3", "AB123"},
		{"9c2jc3010-1r", "9C2JC30101R"},
		// Look-alike characters are NOT merged.
		{"O0", "O0"},
		{"I1", "I1"},
		{"---", ""},
		{"", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, NormalizeVehicleSerialNumber(tt.in), "input %q", tt.in)
	}
}

func TestValidateVehicleSerialNumber(t *testing.T) {
	valid := []string{"ABCD", "ab-123", " SN-1 ", strings.Repeat("A", 40), "1234-5678"}
	for _, s := range valid {
		assert.NoError(t, ValidateVehicleSerialNumber(s), "input %q", s)
	}

	invalid := []string{
		"",
		"SN",
		"A-B",
		"----",
		strings.Repeat("A", 41),
		"AB 123",
		"AB_123",
		"AB.123",
		"ÁB-123",
		"AB-12$",
	}
	for _, s := range invalid {
		assert.Error(t, ValidateVehicleSerialNumber(s), "input %q", s)
	}
}

func TestVehicleCreateRequest_Validate_SerialNumber(t *testing.T) {
	brandID, modelID := "brand_caloi", "model_e-vibe"
	newReq := func(serial string) VehicleCreateRequest {
		return VehicleCreateRequest{
			DisplayName:          "Bike",
			BrandID:              &brandID,
			ModelID:              &modelID,
			Color:                "Preto",
			SerialNumber:         serial,
			SerialNumberPhotoURL: "https://storage.googleapis.com/serial.jpg",
			VehiclePhotoURL:      "https://storage.googleapis.com/vehicle.jpg",
			HasInvoice:           boolPtr(false),
			SelfDeclaration:      true,
		}
	}

	req := newReq("  SN-1234  ")
	assert.NoError(t, req.Validate())
	assert.Equal(t, "SN-1234", req.SerialNumber, "serial number is stored trimmed")

	for _, bad := range []string{"SN", "SN 1234", "SN_1234", strings.Repeat("X", 41)} {
		req := newReq(bad)
		assert.Error(t, req.Validate(), "serial %q", bad)
	}
}

func TestVehicleUpdateRequest_Validate_SerialNumber(t *testing.T) {
	current := &Vehicle{HasInvoice: false}

	serial := "  new-1234 "
	req := VehicleUpdateRequest{SerialNumber: &serial}
	assert.NoError(t, req.Validate(current))
	assert.Equal(t, "new-1234", *req.SerialNumber)

	bad := "no"
	req = VehicleUpdateRequest{SerialNumber: &bad}
	assert.Error(t, req.Validate(current))

	req = VehicleUpdateRequest{}
	assert.NoError(t, req.Validate(current), "serial number omitted leaves the vehicle unchanged")
}
