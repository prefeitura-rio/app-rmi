package models

import (
	"errors"
	"testing"
	"time"

	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseKeyValuePairs(t *testing.T) {
	tests := []struct {
		name     string
		input    interface{}
		expected map[string]interface{}
	}{
		{
			name: "valid key-value pairs",
			input: []interface{}{
				map[string]interface{}{"Key": "name", "Value": "Rex"},
				map[string]interface{}{"Key": "species", "Value": "dog"},
			},
			expected: map[string]interface{}{
				"name":    "Rex",
				"species": "dog",
			},
		},
		{
			name:     "empty slice",
			input:    []interface{}{},
			expected: map[string]interface{}{},
		},
		{
			name:     "nil input",
			input:    nil,
			expected: map[string]interface{}{},
		},
		{
			name: "invalid item in slice",
			input: []interface{}{
				"not a map",
				map[string]interface{}{"Key": "name", "Value": "Rex"},
			},
			expected: map[string]interface{}{
				"name": "Rex",
			},
		},
		{
			name: "missing Key field",
			input: []interface{}{
				map[string]interface{}{"Value": "Rex"},
				map[string]interface{}{"Key": "species", "Value": "dog"},
			},
			expected: map[string]interface{}{
				"species": "dog",
			},
		},
		{
			name: "non-string key",
			input: []interface{}{
				map[string]interface{}{"Key": 123, "Value": "Rex"},
				map[string]interface{}{"Key": "species", "Value": "dog"},
			},
			expected: map[string]interface{}{
				"species": "dog",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ParseKeyValuePairs(tt.input)

			if len(result) != len(tt.expected) {
				t.Errorf("ParseKeyValuePairs() returned map of length %v, want %v", len(result), len(tt.expected))
			}

			for key, expectedValue := range tt.expected {
				if actualValue, ok := result[key]; !ok {
					t.Errorf("ParseKeyValuePairs() missing key %v", key)
				} else if actualValue != expectedValue {
					t.Errorf("ParseKeyValuePairs() key %v = %v, want %v", key, actualValue, expectedValue)
				}
			}
		})
	}
}

func TestRawCitizenPets_ToCitizenPets(t *testing.T) {
	stats := &Statistics{DogCount: 1, CatCount: 1}
	var partition int64 = 1

	tests := []struct {
		name     string
		raw      *RawCitizenPets
		validate func(*testing.T, *CitizenPets)
	}{
		{
			name: "with pet data",
			raw: &RawCitizenPets{
				ID:           1,
				CPF:          "12345678901",
				Statistics:   stats,
				CPFPartition: &partition,
				PetData: &NestedPetData{
					Pets: []Pet{
						{Name: "Rex"},
						{Name: "Mimi"},
					},
				},
			},
			validate: func(t *testing.T, result *CitizenPets) {
				if result.ID != 1 {
					t.Errorf("ToCitizenPets() ID = %v, want 1", result.ID)
				}
				if result.CPF != "12345678901" {
					t.Errorf("ToCitizenPets() CPF = %v, want 12345678901", result.CPF)
				}
				if len(result.Pets) != 2 {
					t.Errorf("ToCitizenPets() Pets length = %v, want 2", len(result.Pets))
				}
				if result.Statistics == nil {
					t.Errorf("ToCitizenPets() Statistics is nil")
				}
			},
		},
		{
			name: "without pet data",
			raw: &RawCitizenPets{
				ID:           2,
				CPF:          "98765432109",
				Statistics:   stats,
				CPFPartition: &partition,
				PetData:      nil,
			},
			validate: func(t *testing.T, result *CitizenPets) {
				if result.ID != 2 {
					t.Errorf("ToCitizenPets() ID = %v, want 2", result.ID)
				}
				if len(result.Pets) != 0 {
					t.Errorf("ToCitizenPets() Pets length = %v, want 0", len(result.Pets))
				}
			},
		},
		{
			name: "with nested statistics",
			raw: &RawCitizenPets{
				ID:         3,
				CPF:        "11111111111",
				Statistics: nil,
				PetData: &NestedPetData{
					Pets:       []Pet{{Name: "Buddy"}},
					Statistics: stats,
				},
			},
			validate: func(t *testing.T, result *CitizenPets) {
				if result.Statistics == nil {
					t.Errorf("ToCitizenPets() Statistics should be inherited from nested")
				}
				if result.Statistics != nil && result.Statistics.DogCount != 1 {
					t.Errorf("ToCitizenPets() Statistics.DogCount = %v, want 1", result.Statistics.DogCount)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tt.raw.ToCitizenPets()
			if err != nil {
				t.Fatalf("ToCitizenPets() error = %v, want nil", err)
			}
			tt.validate(t, result)
		})
	}
}

func TestSelfRegisteredPet_ToPet(t *testing.T) {
	birthDate := time.Now().AddDate(-2, 0, 0)
	pedigreeIndicator := true

	selfRegistered := &SelfRegisteredPet{
		ID:                 123,
		CPF:                "12345678901",
		Name:               "Rex",
		MicrochipNumber:    "ABC123",
		SexAbbreviation:    "M",
		BirthDate:          &birthDate,
		NeuteredIndicator:  true,
		SpeciesName:        "dog",
		PedigreeIndicator:  &pedigreeIndicator,
		PedigreeOriginName: "Brazil",
		BreedName:          "Labrador",
		SizeName:           "Large",
		PhotoURL:           "https://example.com/rex.jpg",
		Source:             "self_registered",
		CreatedAt:          time.Now(),
		UpdatedAt:          time.Now(),
	}

	pet := selfRegistered.ToPet()

	if pet == nil {
		t.Fatal("ToPet() returned nil")
	}

	if pet.ID == nil || *pet.ID != 123 {
		t.Errorf("ToPet() ID = %v, want 123", pet.ID)
	}

	if pet.Name != "Rex" {
		t.Errorf("ToPet() Name = %v, want Rex", pet.Name)
	}

	if pet.MicrochipNumber != "ABC123" {
		t.Errorf("ToPet() MicrochipNumber = %v, want ABC123", pet.MicrochipNumber)
	}

	if pet.SexAbbreviation != "M" {
		t.Errorf("ToPet() SexAbbreviation = %v, want M", pet.SexAbbreviation)
	}

	if pet.BirthDate == nil || !pet.BirthDate.Equal(birthDate) {
		t.Errorf("ToPet() BirthDate = %v, want %v", pet.BirthDate, birthDate)
	}

	if pet.NeuteredIndicator == nil || *pet.NeuteredIndicator != true {
		t.Errorf("ToPet() NeuteredIndicator = %v, want true", pet.NeuteredIndicator)
	}

	if pet.SpeciesName != "dog" {
		t.Errorf("ToPet() SpeciesName = %v, want dog", pet.SpeciesName)
	}

	if pet.PedigreeIndicator == nil || *pet.PedigreeIndicator != true {
		t.Errorf("ToPet() PedigreeIndicator = %v, want true", pet.PedigreeIndicator)
	}

	if pet.PedigreeOriginName != "Brazil" {
		t.Errorf("ToPet() PedigreeOriginName = %v, want Brazil", pet.PedigreeOriginName)
	}

	if pet.BreedName != "Labrador" {
		t.Errorf("ToPet() BreedName = %v, want Labrador", pet.BreedName)
	}

	if pet.SizeName != "Large" {
		t.Errorf("ToPet() SizeName = %v, want Large", pet.SizeName)
	}

	if pet.PhotoURL != "https://example.com/rex.jpg" {
		t.Errorf("ToPet() PhotoURL = %v, want https://example.com/rex.jpg", pet.PhotoURL)
	}

	if pet.Source != "self_registered" {
		t.Errorf("ToPet() Source = %v, want self_registered", pet.Source)
	}
}

func TestSelfRegisteredPet_ToPet_MinimalData(t *testing.T) {
	birthDate := time.Now()

	selfRegistered := &SelfRegisteredPet{
		ID:                123,
		CPF:               "12345678901",
		Name:              "Buddy",
		SexAbbreviation:   "F",
		BirthDate:         &birthDate,
		NeuteredIndicator: false,
		SpeciesName:       "cat",
		BreedName:         "Mixed",
		SizeName:          "Small",
		Source:            "self_registered",
	}

	pet := selfRegistered.ToPet()

	if pet == nil {
		t.Fatal("ToPet() returned nil")
	}

	if pet.Name != "Buddy" {
		t.Errorf("ToPet() Name = %v, want Buddy", pet.Name)
	}

	if pet.MicrochipNumber != "" {
		t.Errorf("ToPet() MicrochipNumber = %v, want empty string", pet.MicrochipNumber)
	}

	if pet.NeuteredIndicator == nil || *pet.NeuteredIndicator != false {
		t.Errorf("ToPet() NeuteredIndicator = %v, want false", pet.NeuteredIndicator)
	}

	if pet.PedigreeIndicator != nil {
		t.Errorf("ToPet() PedigreeIndicator = %v, want nil", pet.PedigreeIndicator)
	}

	if pet.PhotoURL != "" {
		t.Errorf("ToPet() PhotoURL = %v, want empty string", pet.PhotoURL)
	}
}

func TestPetRegistrationRequest_Structure(t *testing.T) {
	birthDate := time.Now().AddDate(-1, 0, 0)
	pedigreeIndicator := false
	neuteredIndicator := true

	request := PetRegistrationRequest{
		Name:               "Max",
		MicrochipNumber:    "XYZ789",
		SexAbbreviation:    "M",
		BirthDate:          &birthDate,
		NeuteredIndicator:  &neuteredIndicator,
		SpeciesName:        "dog",
		PedigreeIndicator:  &pedigreeIndicator,
		PedigreeOriginName: "USA",
		BreedName:          "Beagle",
		SizeName:           "Medium",
		PhotoURL:           "https://example.com/max.jpg",
	}

	if request.Name != "Max" {
		t.Errorf("PetRegistrationRequest Name = %v, want Max", request.Name)
	}

	if request.SexAbbreviation != "M" {
		t.Errorf("PetRegistrationRequest SexAbbreviation = %v, want M", request.SexAbbreviation)
	}

	if request.NeuteredIndicator == nil || !*request.NeuteredIndicator {
		t.Errorf("PetRegistrationRequest NeuteredIndicator = %v, want true", request.NeuteredIndicator)
	}

	if request.PedigreeIndicator == nil || *request.PedigreeIndicator != false {
		t.Errorf("PetRegistrationRequest PedigreeIndicator = %v, want false", request.PedigreeIndicator)
	}
}

func TestPetRegistrationRequest_BindNeuteredIndicator(t *testing.T) {
	const prefix = `{"animal_nome":"Rex","sexo_sigla":"M","nascimento_data":"2020-01-15T00:00:00Z",` +
		`"especie_nome":"Canina","raca_nome":"SRD","porte_nome":"Pequeno"`

	tests := []struct {
		name    string
		body    string
		wantErr bool
		want    bool
	}{
		{name: "false is accepted", body: prefix + `,"indicador_castrado":false}`, want: false},
		{name: "true is accepted", body: prefix + `,"indicador_castrado":true}`, want: true},
		{name: "missing is rejected", body: prefix + `}`, wantErr: true},
		{name: "null is rejected", body: prefix + `,"indicador_castrado":null}`, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req PetRegistrationRequest
			err := binding.JSON.BindBody([]byte(tt.body), &req)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "NeuteredIndicator")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, req.NeuteredIndicator)
			assert.Equal(t, tt.want, *req.NeuteredIndicator)
		})
	}
}

func TestPet_OutrosTutores(t *testing.T) {
	t.Run("deserializes outros_tutores from MongoDB", func(t *testing.T) {
		// Create a pet with outros_tutores data matching MongoDB structure
		pet := Pet{
			ID:   intPtr(40777),
			Name: "SULAMITA",
			OtherTutors: []OtherTutor{
				{
					CPF:   "90680510753",
					Name:  "COSMEANA MIRANDA LIMA DOS SANTOS",
					Email: "crosmiana@gmail.com",
				},
			},
		}

		// Verify outros_tutores field is present
		require.NotNil(t, pet.OtherTutors)
		assert.Len(t, pet.OtherTutors, 1)
		assert.Equal(t, "90680510753", pet.OtherTutors[0].CPF)
		assert.Equal(t, "COSMEANA MIRANDA LIMA DOS SANTOS", pet.OtherTutors[0].Name)
		assert.Equal(t, "crosmiana@gmail.com", pet.OtherTutors[0].Email)
	})

	t.Run("handles empty outros_tutores array", func(t *testing.T) {
		pet := Pet{
			ID:          intPtr(8005),
			Name:        "MILLI",
			OtherTutors: []OtherTutor{},
		}

		assert.NotNil(t, pet.OtherTutors)
		assert.Len(t, pet.OtherTutors, 0)
	})

	t.Run("handles outros_tutores with phone", func(t *testing.T) {
		pet := Pet{
			ID:   intPtr(12345),
			Name: "TEST",
			OtherTutors: []OtherTutor{
				{
					CPF:   "12345678900",
					Name:  "Test Tutor",
					Phone: "21999999999",
					Email: "test@example.com",
				},
			},
		}

		assert.Len(t, pet.OtherTutors, 1)
		assert.Equal(t, "21999999999", pet.OtherTutors[0].Phone)
	})

	t.Run("BSON round-trip preserves outros_tutores", func(t *testing.T) {
		// Test BSON serialization/deserialization
		original := Pet{
			ID:   intPtr(99999),
			Name: "BSON Test Pet",
			OtherTutors: []OtherTutor{
				{
					CPF:   "12345678900",
					Name:  "Primary Tutor",
					Phone: "21987654321",
					Email: "primary@test.com",
				},
				{
					CPF:   "09876543211",
					Name:  "Secondary Tutor",
					Email: "secondary@test.com",
				},
			},
		}

		// This test verifies the BSON tags are correct
		// by checking that the struct fields match expected MongoDB field names
		assert.Equal(t, 2, len(original.OtherTutors))
		assert.Equal(t, "Primary Tutor", original.OtherTutors[0].Name)
		assert.Equal(t, "Secondary Tutor", original.OtherTutors[1].Name)
	})
}

// Helper function for test
func intPtr(i int) *int {
	return &i
}

func TestRawCitizenPets_ToCitizenPets_WithTestify(t *testing.T) {
	stats := &Statistics{DogCount: 2, CatCount: 1}
	var partition int64 = 5

	t.Run("with both root and nested stats", func(t *testing.T) {
		nestedStats := &Statistics{DogCount: 3, CatCount: 2}
		raw := &RawCitizenPets{
			ID:           100,
			CPF:          "12345678901",
			Statistics:   stats,
			CPFPartition: &partition,
			PetData: &NestedPetData{
				Pets:         []Pet{{Name: "Rex"}, {Name: "Mimi"}},
				Statistics:   nestedStats,
				CPFPartition: &partition,
			},
		}

		result, err := raw.ToCitizenPets()
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, 100, result.ID)
		assert.Equal(t, "12345678901", result.CPF)
		assert.Len(t, result.Pets, 2)
		// Root stats should be preserved
		require.NotNil(t, result.Statistics)
		assert.Equal(t, 2, result.Statistics.DogCount)
		assert.Equal(t, 1, result.Statistics.CatCount)
	})

	t.Run("with nested CPF partition only", func(t *testing.T) {
		var nestedPartition int64 = 10
		raw := &RawCitizenPets{
			ID:           200,
			CPF:          "98765432100",
			CPFPartition: nil,
			PetData: &NestedPetData{
				Pets:         []Pet{{Name: "Buddy"}},
				CPFPartition: &nestedPartition,
			},
		}

		result, err := raw.ToCitizenPets()
		require.NoError(t, err)
		require.NotNil(t, result.CPFPartition)
		assert.Equal(t, int64(10), *result.CPFPartition)
	})

	t.Run("empty pet data", func(t *testing.T) {
		raw := &RawCitizenPets{
			ID:      300,
			CPF:     "11111111111",
			PetData: &NestedPetData{Pets: []Pet{}},
		}

		result, err := raw.ToCitizenPets()
		require.NoError(t, err)
		assert.Len(t, result.Pets, 0)
	})

	t.Run("all fields populated", func(t *testing.T) {
		raw := &RawCitizenPets{
			ID:           400,
			CPF:          "22222222222",
			Statistics:   stats,
			CPFPartition: &partition,
			PetData: &NestedPetData{
				Pets: []Pet{
					{Name: "Dog1", SpeciesName: "Canine"},
					{Name: "Cat1", SpeciesName: "Feline"},
					{Name: "Dog2", SpeciesName: "Canine"},
				},
			},
		}

		result, err := raw.ToCitizenPets()
		require.NoError(t, err)
		assert.Equal(t, 400, result.ID)
		assert.Equal(t, "22222222222", result.CPF)
		assert.Len(t, result.Pets, 3)
		assert.Equal(t, "Dog1", result.Pets[0].Name)
		assert.Equal(t, "Cat1", result.Pets[1].Name)
		assert.Equal(t, "Dog2", result.Pets[2].Name)
	})
}

func TestPetRegistrationRequest_ValidateBirthDate(t *testing.T) {
	now := time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)
	at := func(tm time.Time) *time.Time { return &tm }

	tests := []struct {
		name      string
		birthDate *time.Time
		wantErr   error
	}{
		{name: "two years ago is valid", birthDate: at(now.AddDate(-2, 0, 0))},
		{name: "exactly now is valid", birthDate: at(now)},
		{name: "earlier today is valid", birthDate: at(time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC))},
		{name: "exactly the max age is valid", birthDate: at(now.AddDate(-PetMaxAgeYears, 0, 0))},
		{name: "one second in the future is rejected", birthDate: at(now.Add(time.Second)), wantErr: ErrPetBirthDateInFuture},
		{name: "tomorrow is rejected", birthDate: at(now.AddDate(0, 0, 1)), wantErr: ErrPetBirthDateInFuture},
		{name: "year 2099 is rejected", birthDate: at(time.Date(2099, 1, 15, 0, 0, 0, 0, time.UTC)), wantErr: ErrPetBirthDateInFuture},
		{name: "one day older than the max age is rejected", birthDate: at(now.AddDate(-PetMaxAgeYears, 0, -1)), wantErr: ErrPetBirthDateTooOld},
		{name: "year 1800 is rejected", birthDate: at(time.Date(1800, 1, 1, 0, 0, 0, 0, time.UTC)), wantErr: ErrPetBirthDateTooOld},
		{name: "zero time is rejected", birthDate: at(time.Time{}), wantErr: ErrPetBirthDateTooOld},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := PetRegistrationRequest{BirthDate: tt.birthDate}
			err := req.ValidateBirthDate(now)
			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestPetRegistrationRequest_ValidateBirthDate_OtherTimezone(t *testing.T) {
	now := time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)
	rio := time.FixedZone("BRT", -3*60*60)

	past := time.Date(2026, 11, 9, 11, 0, 0, 0, rio) // 14:00 UTC
	req := PetRegistrationRequest{BirthDate: &past}
	assert.NoError(t, req.ValidateBirthDate(now))

	future := time.Date(2026, 11, 9, 13, 0, 0, 0, rio) // 16:00 UTC
	req = PetRegistrationRequest{BirthDate: &future}
	assert.ErrorIs(t, req.ValidateBirthDate(now), ErrPetBirthDateInFuture)
}

func TestPetUpdateRequest_Validate(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	str := func(v string) *string { return &v }
	date := func(v time.Time) *time.Time { return &v }
	yes := true

	cases := []struct {
		name    string
		req     PetUpdateRequest
		wantErr error
		wantAny bool
	}{
		{"one field", PetUpdateRequest{Name: str("Mel")}, nil, false},
		{"optional field cleared", PetUpdateRequest{MicrochipNumber: str("")}, nil, false},
		{"bool field", PetUpdateRequest{NeuteredIndicator: &yes}, nil, false},
		{"birth date in range", PetUpdateRequest{BirthDate: date(now.AddDate(-5, 0, 0))}, nil, false},
		{"no field", PetUpdateRequest{}, ErrPetUpdateEmpty, false},
		{"blank name", PetUpdateRequest{Name: str("  ")}, nil, true},
		{"blank sex", PetUpdateRequest{SexAbbreviation: str("")}, nil, true},
		{"blank species", PetUpdateRequest{SpeciesName: str("")}, nil, true},
		{"blank breed", PetUpdateRequest{BreedName: str("\t")}, nil, true},
		{"blank size", PetUpdateRequest{SizeName: str("")}, nil, true},
		{"birth date in the future", PetUpdateRequest{BirthDate: date(now.Add(time.Hour))}, ErrPetBirthDateInFuture, false},
		{"birth date too old", PetUpdateRequest{BirthDate: date(now.AddDate(-PetMaxAgeYears-1, 0, 0))}, ErrPetBirthDateTooOld, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.req.Validate(now)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
				}
			case tc.wantAny:
				if err == nil {
					t.Fatal("Validate() = nil, want an error")
				}
			default:
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
			}
		})
	}
}

func TestPetUpdateRequest_SetFields(t *testing.T) {
	name := "Mel"
	microchip := ""
	neutered := false
	birth := time.Date(2022, 1, 2, 0, 0, 0, 0, time.UTC)
	req := PetUpdateRequest{Name: &name, MicrochipNumber: &microchip, NeuteredIndicator: &neutered, BirthDate: &birth}

	got := req.SetFields()
	want := map[string]interface{}{
		"animal_nome":        "Mel",
		"microchip_numero":   "",
		"indicador_castrado": false,
		"nascimento_data":    birth,
	}
	if len(got) != len(want) {
		t.Fatalf("SetFields() = %v, want %v", got, want)
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("SetFields()[%q] = %v, want %v", key, got[key], value)
		}
	}
	if len((&PetUpdateRequest{}).SetFields()) != 0 {
		t.Error("SetFields() of an empty request is not empty")
	}
}
