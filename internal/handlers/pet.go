package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.uber.org/zap"

	"github.com/prefeitura-rio/app-rmi/internal/models"
	"github.com/prefeitura-rio/app-rmi/internal/observability"
	"github.com/prefeitura-rio/app-rmi/internal/services"
	"github.com/prefeitura-rio/app-rmi/internal/utils"
)

// GetPets godoc
// @Summary Obter pets associados ao CPF
// @Description Recupera a lista paginada de pets associados ao CPF do cidadão.
// @Tags citizen
// @Accept json
// @Produce json
// @Param cpf path string true "CPF do cidadão (11 dígitos)" minLength(11) maxLength(11)
// @Param page query int false "Número da página (padrão: 1)" minimum(1)
// @Param per_page query int false "Itens por página (padrão: 10, máximo: 100)" minimum(1) maximum(100)
// @Security BearerAuth
// @Success 200 {object} models.PaginatedPets "Lista paginada de pets obtida com sucesso"
// @Failure 400 {object} ErrorResponse "Formato de CPF inválido ou parâmetros de paginação inválidos"
// @Failure 401 {object} ErrorResponse "Token de autenticação não fornecido ou inválido"
// @Failure 403 {object} ErrorResponse "Acesso negado - permissões insuficientes"
// @Failure 429 {object} ErrorResponse "Muitas requisições - limite de taxa excedido"
// @Failure 500 {object} ErrorResponse "Erro interno do servidor"
// @Router /citizen/{cpf}/pets [get]
func GetPets(c *gin.Context) {
	startTime := time.Now()
	ctx, span := otel.Tracer("").Start(c.Request.Context(), "GetPets")
	defer span.End()

	cpf := c.Param("cpf")
	logger := observability.Logger().With(observability.CPFField(cpf))

	// Add CPF to span attributes
	span.SetAttributes(
		observability.CPFAttr(cpf),
		attribute.String("operation", "get_pets"),
		attribute.String("service", "pet"),
	)

	logger.Debug("GetPets called", observability.CPFField(cpf))

	// Validate CPF with tracing
	ctx, cpfSpan := utils.TraceInputValidation(ctx, "cpf_format", "cpf")
	if !utils.ValidateCPF(cpf) {
		utils.RecordErrorInSpan(cpfSpan, fmt.Errorf("invalid CPF format"), map[string]interface{}{
			"cpf": cpf,
		})
		cpfSpan.End()
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid CPF format"})
		return
	}
	cpfSpan.End()

	// Parse pagination parameters with tracing
	ctx, paginationSpan := utils.TraceInputParsing(ctx, "pagination_parameters")
	page, perPage, err := services.ValidatePaginationParams(c.Query("page"), c.Query("per_page"))
	if err != nil {
		utils.RecordErrorInSpan(paginationSpan, err, map[string]interface{}{
			"page_param":     c.Query("page"),
			"per_page_param": c.Query("per_page"),
		})
		paginationSpan.End()
		logger.Error("invalid pagination parameters", zap.Error(err))
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	utils.AddSpanAttribute(paginationSpan, "page", page)
	utils.AddSpanAttribute(paginationSpan, "per_page", perPage)
	paginationSpan.End()

	// Check if pet service is available
	if services.PetServiceInstance == nil {
		logger.Error("pet service not initialized")
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Pet service unavailable"})
		return
	}

	// Query pets with tracing
	ctx, querySpan := utils.TraceDatabaseFind(ctx, "pets", "cpf")
	pets, err := services.PetServiceInstance.GetPetsByCPF(ctx, cpf, page, perPage)
	if err != nil {
		utils.RecordErrorInSpan(querySpan, err, map[string]interface{}{
			"operation": "get_pets_by_cpf",
			"cpf":       cpf,
			"page":      page,
			"per_page":  perPage,
		})
		querySpan.End()
		logger.Error("failed to get pets", zap.Error(err))
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Failed to retrieve pets"})
		return
	}
	utils.AddSpanAttribute(querySpan, "pets_found", len(pets.Data))
	utils.AddSpanAttribute(querySpan, "total_count", pets.Pagination.Total)
	querySpan.End()

	observability.DatabaseOperations.WithLabelValues("find", "success").Inc()

	// Serialize response with tracing
	_, responseSpan := utils.TraceResponseSerialization(ctx, "success")
	c.JSON(http.StatusOK, pets)
	responseSpan.End()

	// Log total operation time
	totalDuration := time.Since(startTime)
	logger.Debug("GetPets completed",
		observability.CPFField(cpf),
		zap.Int("page", page),
		zap.Int("per_page", perPage),
		zap.Int("total_count", pets.Pagination.Total),
		zap.Int("pets_returned", len(pets.Data)),
		zap.Duration("total_duration", totalDuration),
		zap.String("status", "success"))
}

// GetPet godoc
// @Summary Obter pet específico por ID
// @Description Recupera um pet específico associado ao CPF do cidadão pelo ID do pet.
// @Tags citizen
// @Accept json
// @Produce json
// @Param cpf path string true "CPF do cidadão (11 dígitos)" minLength(11) maxLength(11)
// @Param pet_id path int true "ID do pet"
// @Security BearerAuth
// @Success 200 {object} models.Pet "Pet obtido com sucesso"
// @Failure 400 {object} ErrorResponse "Formato de CPF inválido ou ID do pet inválido"
// @Failure 401 {object} ErrorResponse "Token de autenticação não fornecido ou inválido"
// @Failure 403 {object} ErrorResponse "Acesso negado - permissões insuficientes"
// @Failure 404 {object} ErrorResponse "Pet não encontrado"
// @Failure 429 {object} ErrorResponse "Muitas requisições - limite de taxa excedido"
// @Failure 500 {object} ErrorResponse "Erro interno do servidor"
// @Router /citizen/{cpf}/pets/{pet_id} [get]
func GetPet(c *gin.Context) {
	startTime := time.Now()
	ctx, span := otel.Tracer("").Start(c.Request.Context(), "GetPet")
	defer span.End()

	cpf := c.Param("cpf")
	petIDStr := c.Param("pet_id")
	logger := observability.Logger().With(observability.CPFField(cpf), zap.String("pet_id", petIDStr))

	// Add parameters to span attributes
	span.SetAttributes(
		observability.CPFAttr(cpf),
		attribute.String("pet_id", petIDStr),
		attribute.String("operation", "get_pet"),
		attribute.String("service", "pet"),
	)

	logger.Debug("GetPet called", observability.CPFField(cpf), zap.String("pet_id", petIDStr))

	// Validate CPF with tracing
	ctx, cpfSpan := utils.TraceInputValidation(ctx, "cpf_format", "cpf")
	if !utils.ValidateCPF(cpf) {
		utils.RecordErrorInSpan(cpfSpan, fmt.Errorf("invalid CPF format"), map[string]interface{}{
			"cpf": cpf,
		})
		cpfSpan.End()
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid CPF format"})
		return
	}
	cpfSpan.End()

	// Validate and parse pet ID
	ctx, petIDSpan := utils.TraceInputValidation(ctx, "pet_id_format", "pet_id")
	petID, err := strconv.Atoi(petIDStr)
	if err != nil {
		utils.RecordErrorInSpan(petIDSpan, fmt.Errorf("invalid pet ID format"), map[string]interface{}{
			"pet_id": petIDStr,
		})
		petIDSpan.End()
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid pet ID format"})
		return
	}
	utils.AddSpanAttribute(petIDSpan, "pet_id", petID)
	petIDSpan.End()

	// Check if pet service is available
	if services.PetServiceInstance == nil {
		logger.Error("pet service not initialized")
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Pet service unavailable"})
		return
	}

	// Query pet with tracing
	ctx, querySpan := utils.TraceDatabaseFind(ctx, "pets", "pet_by_id")
	pet, err := services.PetServiceInstance.GetPetByID(ctx, cpf, petID)
	if err != nil {
		utils.RecordErrorInSpan(querySpan, err, map[string]interface{}{
			"operation": "get_pet_by_id",
			"cpf":       cpf,
			"pet_id":    petID,
		})
		querySpan.End()
		logger.Error("failed to get pet", zap.Error(err))
		if err.Error() == "pet not found" {
			c.JSON(http.StatusNotFound, ErrorResponse{Error: "Pet not found"})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Failed to retrieve pet"})
		}
		return
	}
	utils.AddSpanAttribute(querySpan, "pet_found", true)
	utils.AddSpanAttribute(querySpan, "pet_name", pet.Name)
	querySpan.End()

	observability.DatabaseOperations.WithLabelValues("find", "success").Inc()

	// Serialize response with tracing
	_, responseSpan := utils.TraceResponseSerialization(ctx, "success")
	c.JSON(http.StatusOK, pet)
	responseSpan.End()

	// Log total operation time
	totalDuration := time.Since(startTime)
	logger.Debug("GetPet completed",
		observability.CPFField(cpf),
		zap.Int("pet_id", petID),
		zap.String("pet_name", pet.Name),
		zap.Duration("total_duration", totalDuration),
		zap.String("status", "success"))
}

// GetPetStats godoc
// @Summary Obter estatísticas de pets do CPF
// @Description Recupera as estatísticas de quantidade de pets por tipo associadas ao CPF do cidadão.
// @Tags citizen
// @Accept json
// @Produce json
// @Param cpf path string true "CPF do cidadão (11 dígitos)" minLength(11) maxLength(11)
// @Security BearerAuth
// @Success 200 {object} models.PetStatsResponse "Estatísticas obtidas com sucesso"
// @Failure 400 {object} ErrorResponse "Formato de CPF inválido"
// @Failure 401 {object} ErrorResponse "Token de autenticação não fornecido ou inválido"
// @Failure 403 {object} ErrorResponse "Acesso negado - permissões insuficientes"
// @Failure 429 {object} ErrorResponse "Muitas requisições - limite de taxa excedido"
// @Failure 500 {object} ErrorResponse "Erro interno do servidor"
// @Router /citizen/{cpf}/pets/stats [get]
func GetPetStats(c *gin.Context) {
	startTime := time.Now()
	ctx, span := otel.Tracer("").Start(c.Request.Context(), "GetPetStats")
	defer span.End()

	cpf := c.Param("cpf")
	logger := observability.Logger().With(observability.CPFField(cpf))

	// Add CPF to span attributes
	span.SetAttributes(
		observability.CPFAttr(cpf),
		attribute.String("operation", "get_pet_stats"),
		attribute.String("service", "pet"),
	)

	logger.Debug("GetPetStats called", observability.CPFField(cpf))

	// Validate CPF with tracing
	ctx, cpfSpan := utils.TraceInputValidation(ctx, "cpf_format", "cpf")
	if !utils.ValidateCPF(cpf) {
		utils.RecordErrorInSpan(cpfSpan, fmt.Errorf("invalid CPF format"), map[string]interface{}{
			"cpf": cpf,
		})
		cpfSpan.End()
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid CPF format"})
		return
	}
	cpfSpan.End()

	// Check if pet service is available
	if services.PetServiceInstance == nil {
		logger.Error("pet service not initialized")
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Pet service unavailable"})
		return
	}

	// Query stats data with tracing
	ctx, querySpan := utils.TraceDatabaseFind(ctx, "pets", "stats")
	stats, err := services.PetServiceInstance.GetPetStats(ctx, cpf)
	if err != nil {
		utils.RecordErrorInSpan(querySpan, err, map[string]interface{}{
			"operation": "get_pet_stats",
			"cpf":       cpf,
		})
		querySpan.End()
		logger.Error("failed to get pet stats", zap.Error(err))
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Failed to retrieve pet statistics"})
		return
	}
	utils.AddSpanAttribute(querySpan, "has_stats", stats.Statistics != nil)
	querySpan.End()

	observability.DatabaseOperations.WithLabelValues("find", "success").Inc()

	// Serialize response with tracing
	_, responseSpan := utils.TraceResponseSerialization(ctx, "success")
	c.JSON(http.StatusOK, stats)
	responseSpan.End()

	// Log total operation time
	totalDuration := time.Since(startTime)
	logger.Debug("GetPetStats completed",
		observability.CPFField(cpf),
		zap.Bool("has_stats", stats.Statistics != nil),
		zap.Duration("total_duration", totalDuration),
		zap.String("status", "success"))
}

// RegisterPet godoc
// @Summary Registrar novo pet
// @Description Registra um novo pet para o CPF do cidadão (auto-declarado).
// @Tags citizen
// @Accept json
// @Produce json
// @Param cpf path string true "CPF do cidadão (11 dígitos)" minLength(11) maxLength(11)
// @Param pet body models.PetRegistrationRequest true "Dados do pet para registro"
// @Security BearerAuth
// @Success 201 {object} models.Pet "Pet registrado com sucesso"
// @Failure 400 {object} ErrorResponse "Formato de CPF inválido ou dados do pet inválidos"
// @Failure 401 {object} ErrorResponse "Token de autenticação não fornecido ou inválido"
// @Failure 403 {object} ErrorResponse "Acesso negado - permissões insuficientes"
// @Failure 429 {object} ErrorResponse "Muitas requisições - limite de taxa excedido"
// @Failure 500 {object} ErrorResponse "Erro interno do servidor"
// @Router /citizen/{cpf}/pets [post]
func RegisterPet(c *gin.Context) {
	startTime := time.Now()
	ctx, span := otel.Tracer("").Start(c.Request.Context(), "RegisterPet")
	defer span.End()

	cpf := c.Param("cpf")
	logger := observability.Logger().With(observability.CPFField(cpf))

	// Add CPF to span attributes
	span.SetAttributes(
		observability.CPFAttr(cpf),
		attribute.String("operation", "register_pet"),
		attribute.String("service", "pet"),
	)

	logger.Debug("RegisterPet called", observability.CPFField(cpf))

	// Validate CPF with tracing
	ctx, cpfSpan := utils.TraceInputValidation(ctx, "cpf_format", "cpf")
	if !utils.ValidateCPF(cpf) {
		utils.RecordErrorInSpan(cpfSpan, fmt.Errorf("invalid CPF format"), map[string]interface{}{
			"cpf": cpf,
		})
		cpfSpan.End()
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid CPF format"})
		return
	}
	cpfSpan.End()

	// Parse and validate request body
	ctx, parseSpan := utils.TraceInputParsing(ctx, "pet_registration_request")
	var req models.PetRegistrationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		utils.RecordErrorInSpan(parseSpan, err, map[string]interface{}{
			"validation_error": err.Error(),
		})
		parseSpan.End()
		logger.Error("invalid pet registration request", zap.Error(err))
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: fmt.Sprintf("Invalid request: %s", err.Error())})
		return
	}
	parseSpan.End()

	ctx, birthDateSpan := utils.TraceInputValidation(ctx, "pet_birth_date", "nascimento_data")
	if err := req.ValidateBirthDate(time.Now()); err != nil {
		utils.RecordErrorInSpan(birthDateSpan, err, map[string]interface{}{
			"error.type": "invalid_pet_birth_date",
		})
		birthDateSpan.End()
		logger.Warn("invalid pet birth date", zap.Error(err))
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	birthDateSpan.End()

	// Check if pet service is available
	if services.PetServiceInstance == nil {
		logger.Error("pet service not initialized")
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Pet service unavailable"})
		return
	}

	// Register pet with tracing
	ctx, registerSpan := utils.TraceBusinessLogic(ctx, "register_pet")
	pet, err := services.PetServiceInstance.RegisterPet(ctx, cpf, &req)
	if err != nil {
		utils.RecordErrorInSpan(registerSpan, err, map[string]interface{}{
			"operation": "register_pet",
			"cpf":       cpf,
			"pet_name":  req.Name,
		})
		registerSpan.End()
		logger.Error("failed to register pet", zap.Error(err))
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Failed to register pet"})
		return
	}
	utils.AddSpanAttribute(registerSpan, "pet_id", *pet.ID)
	utils.AddSpanAttribute(registerSpan, "pet_name", pet.Name)
	registerSpan.End()

	observability.DatabaseOperations.WithLabelValues("insert", "success").Inc()

	// Serialize response with tracing
	_, responseSpan := utils.TraceResponseSerialization(ctx, "success")
	c.JSON(http.StatusCreated, pet)
	responseSpan.End()

	// Log total operation time
	totalDuration := time.Since(startTime)
	logger.Info("RegisterPet completed",
		observability.CPFField(cpf),
		zap.Int("pet_id", *pet.ID),
		zap.String("pet_name", pet.Name),
		zap.Duration("total_duration", totalDuration),
		zap.String("status", "success"))
}

// UpdatePet godoc
// @Summary Atualizar pet autodeclarado
// @Description Atualiza campos de um pet cadastrado pelo próprio cidadão (POST /citizen/{cpf}/pets). Campo omitido não muda; os campos obrigatórios no cadastro não podem ficar vazios. Pets do registro oficial (source curated) não podem ser alterados pela API (409).
// @Tags citizen
// @Accept json
// @Produce json
// @Param cpf path string true "CPF do cidadão (11 dígitos)" minLength(11) maxLength(11)
// @Param pet_id path int true "ID do pet"
// @Param pet body models.PetUpdateRequest true "Campos a atualizar"
// @Security BearerAuth
// @Success 200 {object} models.Pet "Pet atualizado com sucesso"
// @Failure 400 {object} ErrorResponse "CPF, ID do pet ou dados inválidos"
// @Failure 401 {object} ErrorResponse "Token de autenticação não fornecido ou inválido"
// @Failure 403 {object} ErrorResponse "Acesso negado - permissões insuficientes"
// @Failure 404 {object} ErrorResponse "Pet não encontrado"
// @Failure 409 {object} ErrorResponse "Pet do registro oficial não pode ser alterado"
// @Failure 500 {object} ErrorResponse "Erro interno do servidor"
// @Router /citizen/{cpf}/pets/{pet_id} [patch]
func UpdatePet(c *gin.Context) {
	ctx, span := otel.Tracer("").Start(c.Request.Context(), "UpdatePet")
	defer span.End()

	cpf := c.Param("cpf")
	span.SetAttributes(
		observability.CPFAttr(cpf),
		attribute.String("operation", "update_pet"),
		attribute.String("service", "pet"),
	)

	petID, ok := parsePetPathParams(c, cpf)
	if !ok {
		return
	}

	var req models.PetUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: fmt.Sprintf("Invalid request: %s", err.Error())})
		return
	}
	if err := req.Validate(time.Now()); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	if services.PetServiceInstance == nil {
		observability.Logger().Error("pet service not initialized")
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Pet service unavailable"})
		return
	}

	pet, err := services.PetServiceInstance.UpdatePet(ctx, cpf, petID, &req)
	if err != nil {
		utils.RecordErrorInSpan(span, err, map[string]interface{}{"operation": "update_pet", "pet_id": petID})
		writePetChangeError(c, cpf, petID, err, "Failed to update pet")
		return
	}

	observability.DatabaseOperations.WithLabelValues("update", "success").Inc()
	c.JSON(http.StatusOK, pet)
}

// DeletePet godoc
// @Summary Excluir pet autodeclarado
// @Description Remove um pet cadastrado pelo próprio cidadão (POST /citizen/{cpf}/pets): ele sai da listagem e de self_registered_pets_count em /pets/stats. Pets do registro oficial (source curated) não podem ser removidos pela API (409).
// @Tags citizen
// @Accept json
// @Produce json
// @Param cpf path string true "CPF do cidadão (11 dígitos)" minLength(11) maxLength(11)
// @Param pet_id path int true "ID do pet"
// @Security BearerAuth
// @Success 204 "Pet excluído"
// @Failure 400 {object} ErrorResponse "Formato de CPF inválido ou ID do pet inválido"
// @Failure 401 {object} ErrorResponse "Token de autenticação não fornecido ou inválido"
// @Failure 403 {object} ErrorResponse "Acesso negado - permissões insuficientes"
// @Failure 404 {object} ErrorResponse "Pet não encontrado"
// @Failure 409 {object} ErrorResponse "Pet do registro oficial não pode ser removido"
// @Failure 500 {object} ErrorResponse "Erro interno do servidor"
// @Router /citizen/{cpf}/pets/{pet_id} [delete]
func DeletePet(c *gin.Context) {
	ctx, span := otel.Tracer("").Start(c.Request.Context(), "DeletePet")
	defer span.End()

	cpf := c.Param("cpf")
	span.SetAttributes(
		observability.CPFAttr(cpf),
		attribute.String("operation", "delete_pet"),
		attribute.String("service", "pet"),
	)

	petID, ok := parsePetPathParams(c, cpf)
	if !ok {
		return
	}

	if services.PetServiceInstance == nil {
		observability.Logger().Error("pet service not initialized")
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Pet service unavailable"})
		return
	}

	if err := services.PetServiceInstance.DeletePet(ctx, cpf, petID); err != nil {
		utils.RecordErrorInSpan(span, err, map[string]interface{}{"operation": "delete_pet", "pet_id": petID})
		writePetChangeError(c, cpf, petID, err, "Failed to delete pet")
		return
	}

	observability.DatabaseOperations.WithLabelValues("delete", "success").Inc()
	c.Status(http.StatusNoContent)
}

func parsePetPathParams(c *gin.Context, cpf string) (int, bool) {
	if !utils.ValidateCPF(cpf) {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid CPF format"})
		return 0, false
	}
	petID, err := strconv.Atoi(c.Param("pet_id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid pet ID format"})
		return 0, false
	}
	return petID, true
}

func writePetChangeError(c *gin.Context, cpf string, petID int, err error, internalMessage string) {
	switch {
	case errors.Is(err, services.ErrPetNotFound):
		c.JSON(http.StatusNotFound, ErrorResponse{Error: "Pet not found"})
	case errors.Is(err, services.ErrPetNotEditable):
		c.JSON(http.StatusConflict, ErrorResponse{Error: "Pet from the official registry cannot be modified"})
	case errors.Is(err, models.ErrPetUpdateEmpty):
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
	default:
		observability.Logger().Error(internalMessage,
			observability.CPFField(cpf),
			zap.Int("pet_id", petID),
			zap.Error(err))
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: internalMessage})
	}
}
