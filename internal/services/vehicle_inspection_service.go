package services

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/sync/errgroup"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/models"
)

const (
	// inspectionMaxConductorsPerVehicle bounds the accepted conductors listed per vehicle.
	inspectionMaxConductorsPerVehicle = 50
	// inspectionSerialFetchLimit bounds the registrations read for one serial number
	// (active and deleted). Beyond it the result is flagged as truncated.
	inspectionSerialFetchLimit = 100
	// inspectionSerialMaxRecords bounds the active and the previous registrations returned.
	inspectionSerialMaxRecords = 20
	// inspectionLowConfidenceActiveRecords: a serial number shared by more active
	// registrations than this is more likely junk than a real duplicate.
	inspectionLowConfidenceActiveRecords = 5
	// inspectionCatalogOtherBrandID is the catalog sentinel for "Outro".
	inspectionCatalogOtherBrandID = models.VehicleBrandOutroID
)

// ErrInspectionPersonNotFound is returned when the CPF has no active vehicle (owner or
// accepted conductor).
var ErrInspectionPersonNotFound = errors.New("person has no active vehicle")

// VehicleInspectionServiceInstance is the process-wide inspection service used by handlers.
var VehicleInspectionServiceInstance *VehicleInspectionService

// VehicleInspectionService serves the SEOP inspection reads of Mobilidade registrations.
// Every query is an equality lookup on an existing index (owner_cpf, conductor_cpf,
// vehicle_id, serial_number_normalized, _id), so the cost does not grow with the base.
type VehicleInspectionService struct {
	base *VehicleService
}

// NewVehicleInspectionService creates the service on top of the vehicle service.
func NewVehicleInspectionService(base *VehicleService) *VehicleInspectionService {
	return &VehicleInspectionService{base: base}
}

// InitVehicleInspectionService initializes VehicleInspectionServiceInstance. It must run
// after InitVehicleService.
func InitVehicleInspectionService() {
	VehicleInspectionServiceInstance = NewVehicleInspectionService(VehicleServiceInstance)
}

// serialRecord is the part of a registration that decides the duplicate-serial alert.
type serialRecord struct {
	OwnerCPF string
	// BrandKey is the catalog brand id, or "" when the brand is free text, "Outro" or unknown.
	BrandKey string
	Active   bool
}

type serialAlertResult struct {
	Level          models.InspectionSerialAlertLevel
	ActiveRecords  int
	DistinctOwners int
}

func brandKeyOf(v *models.Vehicle) string {
	if v.BrandID == nil || *v.BrandID == "" || *v.BrandID == inspectionCatalogOtherBrandID || hasFreeText(v.BrandOther) {
		return ""
	}
	return *v.BrandID
}

func serialRecordOf(v *models.Vehicle) serialRecord {
	return serialRecord{OwnerCPF: v.OwnerCPF, BrandKey: brandKeyOf(v), Active: v.DeletedAt == nil}
}

// computeSerialAlert applies the duplicate-serial rules to every registration (active and
// deleted) of one normalized serial number:
//
//   - high: 2+ active registrations of different owners and at most one catalog brand;
//   - medium: 2+ active registrations of different owners, with different catalog brands;
//   - info: the same owner registered it twice, or a deleted registration belongs to
//     someone who is not an active owner;
//   - none: otherwise.
func computeSerialAlert(records []serialRecord) serialAlertResult {
	activeOwners := map[string]struct{}{}
	catalogBrands := map[string]struct{}{}
	active := 0
	for _, r := range records {
		if !r.Active {
			continue
		}
		active++
		activeOwners[r.OwnerCPF] = struct{}{}
		if r.BrandKey != "" {
			catalogBrands[r.BrandKey] = struct{}{}
		}
	}
	res := serialAlertResult{Level: models.InspectionAlertNone, ActiveRecords: active, DistinctOwners: len(activeOwners)}

	switch {
	case active >= 2 && len(activeOwners) >= 2:
		if len(catalogBrands) >= 2 {
			res.Level = models.InspectionAlertMedium
		} else {
			res.Level = models.InspectionAlertHigh
		}
		return res
	case active >= 2:
		res.Level = models.InspectionAlertInfo
		return res
	}
	for _, r := range records {
		if r.Active {
			continue
		}
		if _, isActiveOwner := activeOwners[r.OwnerCPF]; !isActiveOwner {
			res.Level = models.InspectionAlertInfo
			break
		}
	}
	return res
}

// isLowConfidenceSerial flags serial numbers that are probably junk: one repeated
// character ("0000") or shared by many active registrations.
func isLowConfidenceSerial(normalized string, activeRecords int) bool {
	if activeRecords > inspectionLowConfidenceActiveRecords {
		return true
	}
	if len(normalized) < 2 {
		return false
	}
	return strings.Count(normalized, normalized[:1]) == len(normalized)
}

// findSerialRecords reads the registrations (active and deleted) of a normalized serial
// number, oldest first, through idx_mobilidade_vehicles_serial_normalized.
func (s *VehicleInspectionService) findSerialRecords(ctx context.Context, normalized string) (records []models.Vehicle, truncated bool, err error) {
	cursor, err := s.base.vehicles().Find(ctx,
		bson.M{"serial_number_normalized": normalized},
		options.Find().
			SetSort(bson.D{{Key: "created_at", Value: 1}}).
			SetLimit(inspectionSerialFetchLimit+1))
	if err != nil {
		return nil, false, fmt.Errorf("find serial records: %w", err)
	}
	if err := cursor.All(ctx, &records); err != nil {
		return nil, false, fmt.Errorf("decode serial records: %w", err)
	}
	if len(records) > inspectionSerialFetchLimit {
		records = records[:inspectionSerialFetchLimit]
		truncated = true
	}
	sort.SliceStable(records, func(i, j int) bool {
		if !records[i].CreatedAt.Equal(records[j].CreatedAt) {
			return records[i].CreatedAt.Before(records[j].CreatedAt)
		}
		return records[i].ID.Hex() < records[j].ID.Hex()
	})
	return records, truncated, nil
}

func recordsToSerialRecords(vehicles []models.Vehicle) []serialRecord {
	out := make([]serialRecord, 0, len(vehicles))
	for i := range vehicles {
		out = append(out, serialRecordOf(&vehicles[i]))
	}
	return out
}

// loadContacts resolves name, phone and e-mail of distinct CPFs with two batched queries
// (citizens and self-declared, both by the unique cpf_1 index), applying the same
// precedence as the rest of Mobilidade. It reads MongoDB directly instead of the
// DataManager: a read per person would cost two round trips each, and a citizen without a
// self-declared document (the common case) counts as a failure of the DataManager circuit
// breaker, which would blank every name in the inspection once enough of them were missed.
// A write still in the Redis buffer (a few seconds) is not seen here.
func (s *VehicleInspectionService) loadContacts(ctx context.Context, cpfs []string) (map[string]models.InspectionContact, error) {
	distinct := make([]string, 0, len(cpfs))
	seen := map[string]struct{}{}
	for _, cpf := range cpfs {
		if cpf == "" {
			continue
		}
		if _, ok := seen[cpf]; ok {
			continue
		}
		seen[cpf] = struct{}{}
		distinct = append(distinct, cpf)
	}
	out := make(map[string]models.InspectionContact, len(distinct))
	if len(distinct) == 0 {
		return out, nil
	}

	var (
		citizens     []models.Citizen
		selfDeclared []models.SelfDeclaredData
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		cursor, err := s.base.database.Collection(config.AppConfig.CitizenCollection).Find(gctx,
			bson.M{"cpf": bson.M{"$in": distinct}},
			options.Find().SetProjection(bson.M{"cpf": 1, "nome": 1, "nome_social": 1, "telefone": 1, "email": 1}))
		if err != nil {
			return fmt.Errorf("find citizens: %w", err)
		}
		if err := cursor.All(gctx, &citizens); err != nil {
			return fmt.Errorf("decode citizens: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		cursor, err := s.base.database.Collection(config.AppConfig.SelfDeclaredCollection).Find(gctx,
			bson.M{"cpf": bson.M{"$in": distinct}},
			options.Find().SetProjection(bson.M{"cpf": 1, "nome_exibicao": 1, "telefone": 1, "email": 1}))
		if err != nil {
			return fmt.Errorf("find self-declared: %w", err)
		}
		if err := cursor.All(gctx, &selfDeclared); err != nil {
			return fmt.Errorf("decode self-declared: %w", err)
		}
		return nil
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}

	citizenByCPF := make(map[string]*models.Citizen, len(citizens))
	for i := range citizens {
		citizenByCPF[citizens[i].CPF] = &citizens[i]
	}
	sdByCPF := make(map[string]*models.SelfDeclaredData, len(selfDeclared))
	for i := range selfDeclared {
		sdByCPF[selfDeclared[i].CPF] = &selfDeclared[i]
	}
	for _, cpf := range distinct {
		name, phone, email := contactFieldsFromDocs(citizenByCPF[cpf], sdByCPF[cpf])
		out[cpf] = models.InspectionContact{CPF: cpf, Name: name, Phone: phone, Email: email}
	}
	return out, nil
}

// catalogNames loads, in two batched queries, the catalog names of the brand and model ids
// of vehicles whose brand/model is not free text.
func (s *VehicleInspectionService) catalogNames(ctx context.Context, vehicles []models.Vehicle) (brands, modelNames map[string]string) {
	var brandIDs, modelIDs []string
	seenBrand, seenModel := map[string]struct{}{}, map[string]struct{}{}
	for i := range vehicles {
		v := &vehicles[i]
		if v.BrandID != nil && *v.BrandID != "" && !hasFreeText(v.BrandOther) {
			if _, ok := seenBrand[*v.BrandID]; !ok {
				seenBrand[*v.BrandID] = struct{}{}
				brandIDs = append(brandIDs, *v.BrandID)
			}
		}
		if v.ModelID != nil && *v.ModelID != "" && !hasFreeText(v.ModelOther) {
			if _, ok := seenModel[*v.ModelID]; !ok {
				seenModel[*v.ModelID] = struct{}{}
				modelIDs = append(modelIDs, *v.ModelID)
			}
		}
	}
	var g errgroup.Group
	g.Go(func() error { brands = s.base.loadBrandNames(ctx, brandIDs); return nil })
	g.Go(func() error { modelNames = s.base.loadModelNames(ctx, modelIDs); return nil })
	_ = g.Wait()
	return brands, modelNames
}

// displayBrandModel gives the text shown for the brand and model: the free text typed by
// the citizen when there is one, otherwise the catalog name.
func displayBrandModel(v *models.Vehicle, brands, modelNames map[string]string) (brand, model string) {
	switch {
	case hasFreeText(v.BrandOther):
		brand = strings.TrimSpace(*v.BrandOther)
	case v.BrandID != nil:
		brand = brands[*v.BrandID]
	}
	switch {
	case hasFreeText(v.ModelOther):
		model = strings.TrimSpace(*v.ModelOther)
	case v.ModelID != nil:
		model = modelNames[*v.ModelID]
	}
	return brand, model
}

func serialQueryKey(v *models.Vehicle) string {
	if v.SerialNumberNormalized != "" {
		return v.SerialNumberNormalized
	}
	// Registered before the field existed (backfill not run yet).
	return models.NormalizeVehicleSerialNumber(v.SerialNumber)
}

// GetPerson returns the inspected person and every active equipment linked to the CPF
// (owner, or conductor with an accepted link), with the duplicate-serial alert of each.
func (s *VehicleInspectionService) GetPerson(ctx context.Context, cpf string) (*models.InspectionPersonResponse, error) {
	var (
		owned []models.Vehicle
		links []models.VehicleConductor
	)
	g1, g1ctx := errgroup.WithContext(ctx)
	g1.Go(func() error {
		cursor, err := s.base.vehicles().Find(g1ctx, bson.M{"owner_cpf": cpf, "deleted_at": nil})
		if err != nil {
			return fmt.Errorf("find owned vehicles: %w", err)
		}
		if err := cursor.All(g1ctx, &owned); err != nil {
			return fmt.Errorf("decode owned vehicles: %w", err)
		}
		return nil
	})
	g1.Go(func() error {
		cursor, err := s.base.conductors().Find(g1ctx,
			bson.M{"conductor_cpf": cpf, "status": models.ConductorStatusAccepted},
			options.Find().SetProjection(bson.M{"vehicle_id": 1}))
		if err != nil {
			return fmt.Errorf("find conductor links: %w", err)
		}
		if err := cursor.All(g1ctx, &links); err != nil {
			return fmt.Errorf("decode conductor links: %w", err)
		}
		return nil
	})
	if err := g1.Wait(); err != nil {
		return nil, err
	}

	ownedIDs := make([]primitive.ObjectID, 0, len(owned))
	ownedSet := make(map[primitive.ObjectID]struct{}, len(owned))
	for i := range owned {
		ownedIDs = append(ownedIDs, owned[i].ID)
		ownedSet[owned[i].ID] = struct{}{}
	}
	var linkedIDs []primitive.ObjectID
	for _, l := range links {
		if _, isOwned := ownedSet[l.VehicleID]; !isOwned {
			linkedIDs = append(linkedIDs, l.VehicleID)
		}
	}

	var (
		linked     []models.Vehicle
		conductors []models.VehicleConductor
	)
	g2, g2ctx := errgroup.WithContext(ctx)
	if len(linkedIDs) > 0 {
		g2.Go(func() error {
			cursor, err := s.base.vehicles().Find(g2ctx, bson.M{"_id": bson.M{"$in": linkedIDs}, "deleted_at": nil})
			if err != nil {
				return fmt.Errorf("find linked vehicles: %w", err)
			}
			if err := cursor.All(g2ctx, &linked); err != nil {
				return fmt.Errorf("decode linked vehicles: %w", err)
			}
			return nil
		})
	}
	if len(ownedIDs) > 0 {
		g2.Go(func() error {
			cursor, err := s.base.conductors().Find(g2ctx,
				bson.M{"vehicle_id": bson.M{"$in": ownedIDs}, "status": models.ConductorStatusAccepted},
				options.Find().
					SetSort(bson.D{{Key: "created_at", Value: 1}}).
					SetLimit(int64(len(ownedIDs))*inspectionMaxConductorsPerVehicle))
			if err != nil {
				return fmt.Errorf("find conductors: %w", err)
			}
			if err := cursor.All(g2ctx, &conductors); err != nil {
				return fmt.Errorf("decode conductors: %w", err)
			}
			return nil
		})
	}
	if err := g2.Wait(); err != nil {
		return nil, err
	}

	all := make([]models.Vehicle, 0, len(owned)+len(linked))
	all = append(all, owned...)
	all = append(all, linked...)
	if len(all) == 0 {
		return nil, ErrInspectionPersonNotFound
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].CreatedAt.After(all[j].CreatedAt)
		}
		return all[i].ID.Hex() > all[j].ID.Hex()
	})

	conductorsByVehicle := map[primitive.ObjectID][]models.VehicleConductor{}
	for _, c := range conductors {
		if len(conductorsByVehicle[c.VehicleID]) < inspectionMaxConductorsPerVehicle {
			conductorsByVehicle[c.VehicleID] = append(conductorsByVehicle[c.VehicleID], c)
		}
	}

	contactCPFs := []string{cpf}
	serialKeys := map[string]struct{}{}
	for i := range all {
		v := &all[i]
		if v.OwnerCPF != cpf {
			contactCPFs = append(contactCPFs, v.OwnerCPF)
		}
		for _, c := range conductorsByVehicle[v.ID] {
			contactCPFs = append(contactCPFs, c.ConductorCPF)
		}
		serialKeys[serialQueryKey(v)] = struct{}{}
	}

	var (
		contacts   map[string]models.InspectionContact
		brandNames map[string]string
		modelNames map[string]string
		alerts     = make(map[string]serialAlertResult, len(serialKeys))
		alertsMu   sync.Mutex
	)
	g3, g3ctx := errgroup.WithContext(ctx)
	g3.Go(func() error {
		var err error
		contacts, err = s.loadContacts(g3ctx, contactCPFs)
		return err
	})
	g3.Go(func() error { brandNames, modelNames = s.catalogNames(g3ctx, all); return nil })
	for key := range serialKeys {
		g3.Go(func() error {
			recs, _, err := s.findSerialRecords(g3ctx, key)
			if err != nil {
				return err
			}
			alertsMu.Lock()
			alerts[key] = computeSerialAlert(recordsToSerialRecords(recs))
			alertsMu.Unlock()
			return nil
		})
	}
	if err := g3.Wait(); err != nil {
		return nil, err
	}

	resp := &models.InspectionPersonResponse{
		Person:   contacts[cpf],
		Vehicles: make([]models.InspectionVehicle, 0, len(all)),
	}
	resp.Person.CPF = cpf
	for i := range all {
		v := &all[i]
		brand, model := displayBrandModel(v, brandNames, modelNames)
		iv := models.InspectionVehicle{
			ID:                        v.ID.Hex(),
			DisplayName:               v.DisplayName,
			VehicleType:               v.VehicleType,
			BrandName:                 brand,
			ModelName:                 model,
			Color:                     v.Color,
			SerialNumber:              v.SerialNumber,
			RegistrationNumber:        v.RegistrationNumber,
			HasInvoice:                v.HasInvoice,
			CreatedAt:                 v.CreatedAt,
			SerialNumberPhotoURL:      v.SerialNumberPhotoURL,
			SerialNumberPhotoFileName: v.SerialNumberPhotoFileName,
			VehiclePhotoURL:           v.VehiclePhotoURL,
			VehiclePhotoFileName:      v.VehiclePhotoFileName,
			InvoicePhotoURL:           v.InvoicePhotoURL,
			InvoicePhotoFileName:      v.InvoicePhotoFileName,
			Conductors:                []models.InspectionContact{},
		}
		if a, ok := alerts[serialQueryKey(v)]; ok {
			iv.SerialAlert = models.InspectionSerialAlert{Level: a.Level, ActiveRecords: a.ActiveRecords}
		} else {
			iv.SerialAlert = models.InspectionSerialAlert{Level: models.InspectionAlertNone}
		}

		if v.OwnerCPF == cpf {
			iv.Role = models.VehicleRoleOwner
			for _, c := range conductorsByVehicle[v.ID] {
				iv.Conductors = append(iv.Conductors, mergeConductorContact(c, contacts[c.ConductorCPF]))
			}
		} else {
			iv.Role = models.VehicleRoleConductor
			owner := contacts[v.OwnerCPF]
			owner.CPF = v.OwnerCPF
			iv.Owner = &owner
		}
		resp.Vehicles = append(resp.Vehicles, iv)
	}
	return resp, nil
}

// mergeConductorContact overlays the live citizen contact on the invite snapshot: a
// non-empty live value wins, an empty one keeps the snapshot.
func mergeConductorContact(link models.VehicleConductor, live models.InspectionContact) models.InspectionContact {
	out := models.InspectionContact{
		CPF:   link.ConductorCPF,
		Name:  link.ConductorName,
		Phone: link.Phone,
		Email: link.NotifyEmail,
	}
	if live.Name != "" {
		out.Name = live.Name
	}
	if live.Phone != "" {
		out.Phone = live.Phone
	}
	if live.Email != "" {
		out.Email = live.Email
	}
	return out
}

// SearchBySerial returns every registration of a serial number, with the alert level.
// An unknown serial number is not an error: the answer has no records (the equipment is
// not registered), which is itself useful in an inspection.
func (s *VehicleInspectionService) SearchBySerial(ctx context.Context, serialInput string) (*models.InspectionSerialResponse, error) {
	serialInput = strings.TrimSpace(serialInput)
	if err := models.ValidateVehicleSerialNumber(serialInput); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMobilidadeInvalidInput, err.Error())
	}
	normalized := models.NormalizeVehicleSerialNumber(serialInput)

	docs, truncated, err := s.findSerialRecords(ctx, normalized)
	if err != nil {
		return nil, err
	}

	var active, previous []models.Vehicle
	for i := range docs {
		if docs[i].DeletedAt == nil {
			active = append(active, docs[i])
		} else {
			previous = append(previous, docs[i])
		}
	}
	alert := computeSerialAlert(recordsToSerialRecords(docs))

	// The alert uses every registration read; the lists are capped.
	if len(active) > inspectionSerialMaxRecords {
		active = active[:inspectionSerialMaxRecords]
		truncated = true
	}
	if len(previous) > inspectionSerialMaxRecords {
		// Most recent history first matters more than the oldest.
		previous = previous[len(previous)-inspectionSerialMaxRecords:]
		truncated = true
	}

	resp := &models.InspectionSerialResponse{
		SerialNumberNormalized: normalized,
		Alert: models.InspectionSerialAlertDetail{
			Level:          alert.Level,
			ActiveRecords:  alert.ActiveRecords,
			DistinctOwners: alert.DistinctOwners,
			LowConfidence:  isLowConfidenceSerial(normalized, alert.ActiveRecords),
		},
		Records:         []models.InspectionSerialRecord{},
		PreviousRecords: []models.InspectionPreviousRecord{},
		Truncated:       truncated,
	}
	if len(active) == 0 && len(previous) == 0 {
		return resp, nil
	}

	shown := make([]models.Vehicle, 0, len(active)+len(previous))
	shown = append(shown, active...)
	shown = append(shown, previous...)
	ownerCPFs := make([]string, 0, len(shown))
	for i := range shown {
		ownerCPFs = append(ownerCPFs, shown[i].OwnerCPF)
	}
	activeIDs := make([]primitive.ObjectID, 0, len(active))
	for i := range active {
		activeIDs = append(activeIDs, active[i].ID)
	}

	var (
		contacts   map[string]models.InspectionContact
		brandNames map[string]string
		modelNames map[string]string
		counts     = map[primitive.ObjectID]int{}
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		var err error
		contacts, err = s.loadContacts(gctx, ownerCPFs)
		return err
	})
	g.Go(func() error { brandNames, modelNames = s.catalogNames(gctx, shown); return nil })
	if len(activeIDs) > 0 {
		g.Go(func() error {
			var err error
			counts, err = s.countAcceptedConductors(gctx, activeIDs)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	for i := range active {
		v := &active[i]
		brand, model := displayBrandModel(v, brandNames, modelNames)
		owner := contacts[v.OwnerCPF]
		owner.CPF = v.OwnerCPF
		resp.Records = append(resp.Records, models.InspectionSerialRecord{
			VehicleID:          v.ID.Hex(),
			DisplayName:        v.DisplayName,
			VehicleType:        v.VehicleType,
			BrandName:          brand,
			ModelName:          model,
			Color:              v.Color,
			SerialNumber:       v.SerialNumber,
			RegistrationNumber: v.RegistrationNumber,
			CreatedAt:          v.CreatedAt,
			FirstRegistered:    i == 0 && len(active) > 1,
			Owner:              owner,
			ConductorsCount:    counts[v.ID],
		})
	}
	// Most recent deletion first.
	for i := len(previous) - 1; i >= 0; i-- {
		v := &previous[i]
		brand, model := displayBrandModel(v, brandNames, modelNames)
		// The history shows who owned it, not how to reach them.
		prevOwner := models.InspectionContact{CPF: v.OwnerCPF, Name: contacts[v.OwnerCPF].Name}
		resp.PreviousRecords = append(resp.PreviousRecords, models.InspectionPreviousRecord{
			BrandName: brand,
			ModelName: model,
			Owner:     prevOwner,
			CreatedAt: v.CreatedAt,
			DeletedAt: v.DeletedAt,
		})
	}
	return resp, nil
}

// countAcceptedConductors counts the accepted conductors of each vehicle in one aggregation
// (idx_mobilidade_conductors_vehicle_status).
func (s *VehicleInspectionService) countAcceptedConductors(ctx context.Context, vehicleIDs []primitive.ObjectID) (map[primitive.ObjectID]int, error) {
	cursor, err := s.base.conductors().Aggregate(ctx, bson.A{
		bson.M{"$match": bson.M{"vehicle_id": bson.M{"$in": vehicleIDs}, "status": models.ConductorStatusAccepted}},
		bson.M{"$group": bson.M{"_id": "$vehicle_id", "n": bson.M{"$sum": 1}}},
	})
	if err != nil {
		return nil, fmt.Errorf("count conductors: %w", err)
	}
	var rows []struct {
		ID primitive.ObjectID `bson:"_id"`
		N  int                `bson:"n"`
	}
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("decode conductor counts: %w", err)
	}
	out := make(map[primitive.ObjectID]int, len(rows))
	for _, r := range rows {
		out[r.ID] = r.N
	}
	return out, nil
}
