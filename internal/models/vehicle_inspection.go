package models

import "time"

// InspectionSerialAlertLevel classifies how suspicious the registrations of one serial
// number are for the SEOP inspection agents. It is a hint to check the documents, not
// proof of theft (resale without de-registration and typos look the same).
type InspectionSerialAlertLevel string

const (
	// InspectionAlertHigh: 2+ active registrations of different owners, same brand
	// (or a brand that is not in the catalog).
	InspectionAlertHigh InspectionSerialAlertLevel = "high"
	// InspectionAlertMedium: 2+ active registrations of different owners, different
	// catalog brands (may be a coincidence between manufacturers).
	InspectionAlertMedium InspectionSerialAlertLevel = "medium"
	// InspectionAlertInfo: the same owner registered twice, or the serial number has
	// history under another owner (deleted registration).
	InspectionAlertInfo InspectionSerialAlertLevel = "info"
	// InspectionAlertNone: a single active registration and no foreign history.
	InspectionAlertNone InspectionSerialAlertLevel = "none"
)

// InspectionContact is a person shown to the inspection agent.
type InspectionContact struct {
	CPF   string `json:"cpf"`
	Name  string `json:"name"`
	Phone string `json:"phone"`
	Email string `json:"email"`
}

// InspectionSerialAlert is the duplicate-serial summary of one equipment.
type InspectionSerialAlert struct {
	Level InspectionSerialAlertLevel `json:"level" enums:"high,medium,info,none"`
	// ActiveRecords counts the non-deleted registrations that share the serial number.
	ActiveRecords int `json:"active_records"`
}

// InspectionVehicle is one equipment linked to the inspected person.
type InspectionVehicle struct {
	ID                 string      `json:"id"`
	Role               VehicleRole `json:"role"`
	DisplayName        string      `json:"display_name"`
	VehicleType        VehicleType `json:"vehicle_type"`
	BrandName          string      `json:"brand_name"`
	ModelName          string      `json:"model_name"`
	Color              string      `json:"color"`
	SerialNumber       string      `json:"serial_number"`
	RegistrationNumber string      `json:"registration_number" example:"RJ-E-000001"`
	HasInvoice         bool        `json:"has_invoice"`
	CreatedAt          time.Time   `json:"created_at"`

	// File URLs are the stable object URLs (not signed); the portal signs the read.
	SerialNumberPhotoURL      string  `json:"serial_number_photo_url"`
	SerialNumberPhotoFileName *string `json:"serial_number_photo_file_name,omitempty"`
	VehiclePhotoURL           string  `json:"vehicle_photo_url"`
	VehiclePhotoFileName      *string `json:"vehicle_photo_file_name,omitempty"`
	InvoicePhotoURL           *string `json:"invoice_photo_url" extensions:"x-nullable"`
	InvoicePhotoFileName      *string `json:"invoice_photo_file_name,omitempty"`

	// Owner is set when the person is a conductor of the vehicle.
	Owner *InspectionContact `json:"owner" extensions:"x-nullable"`
	// Conductors are the accepted conductors; set when the person is the owner.
	Conductors []InspectionContact `json:"conductors"`

	SerialAlert InspectionSerialAlert `json:"serial_alert"`
}

// InspectionPersonResponse is the answer of GET /mobilidade/inspection/people/{cpf}.
type InspectionPersonResponse struct {
	Person   InspectionContact   `json:"person"`
	Vehicles []InspectionVehicle `json:"vehicles"`
}

// InspectionSerialAlertDetail is the alert of a serial number search.
type InspectionSerialAlertDetail struct {
	Level          InspectionSerialAlertLevel `json:"level" enums:"high,medium,info,none"`
	ActiveRecords  int                        `json:"active_records"`
	DistinctOwners int                        `json:"distinct_owners"`
	// LowConfidence marks serial numbers that are probably junk ("0000", a single
	// repeated character) or are shared by more than 5 active registrations.
	LowConfidence bool `json:"low_confidence"`
}

// InspectionSerialRecord is an active registration of the searched serial number.
type InspectionSerialRecord struct {
	VehicleID          string      `json:"vehicle_id"`
	DisplayName        string      `json:"display_name"`
	VehicleType        VehicleType `json:"vehicle_type"`
	BrandName          string      `json:"brand_name"`
	ModelName          string      `json:"model_name"`
	Color              string      `json:"color"`
	SerialNumber       string      `json:"serial_number"`
	RegistrationNumber string      `json:"registration_number" example:"RJ-E-000001"`
	CreatedAt          time.Time   `json:"created_at"`
	// FirstRegistered marks the oldest active registration of the serial number, the one
	// most likely to belong to the legitimate owner (compare with the invoice).
	FirstRegistered bool              `json:"first_registered"`
	Owner           InspectionContact `json:"owner"`
	ConductorsCount int               `json:"conductors_count"`
}

// InspectionPreviousRecord is a deleted registration of the searched serial number.
type InspectionPreviousRecord struct {
	BrandName string            `json:"brand_name"`
	ModelName string            `json:"model_name"`
	Owner     InspectionContact `json:"owner"`
	CreatedAt time.Time         `json:"created_at"`
	DeletedAt *time.Time        `json:"deleted_at"`
}

// InspectionSerialResponse is the answer of GET /mobilidade/inspection/vehicles.
type InspectionSerialResponse struct {
	SerialNumberNormalized string                      `json:"serial_number_normalized"`
	Alert                  InspectionSerialAlertDetail `json:"alert"`
	Records                []InspectionSerialRecord    `json:"records"`
	PreviousRecords        []InspectionPreviousRecord  `json:"previous_records"`
	// Truncated is true when the serial number has more registrations than the ones
	// returned (the search is capped).
	Truncated bool `json:"truncated"`
}
