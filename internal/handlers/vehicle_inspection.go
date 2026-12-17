package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/prefeitura-rio/app-rmi/internal/middleware"
	"github.com/prefeitura-rio/app-rmi/internal/observability"
	"github.com/prefeitura-rio/app-rmi/internal/services"
	"github.com/prefeitura-rio/app-rmi/internal/utils"
)

// inspectionRequestTimeout bounds one inspection lookup (all queries are indexed
// equality reads; this is a safety net, not an expected duration).
const inspectionRequestTimeout = 5 * time.Second

// GetInspectionPerson godoc
// @Summary Consultar pessoa e equipamentos (fiscalização SEOP)
// @Description Para os agentes da SEOP (admin, superadmin, cadmicro:admin ou cadmicro:editor no Heimdall). Retorna os dados da pessoa e todos os equipamentos ativos vinculados ao CPF, como proprietário ou condutor aceito: identificação, URLs estáveis dos arquivos (a assinatura de leitura é feita pelo portal), condutores aceitos (se proprietário), proprietário (se condutor) e o alerta de número de série duplicado de cada equipamento. Cada consulta é registrada na auditoria.
// @Tags mobilidade
// @Accept json
// @Produce json
// @Param cpf path string true "CPF da pessoa (11 dígitos)" minLength(11) maxLength(11)
// @Security BearerAuth
// @Success 200 {object} models.InspectionPersonResponse "Pessoa e equipamentos"
// @Failure 400 {object} ErrorResponse "CPF inválido"
// @Failure 401 {object} ErrorResponse "Não autenticado"
// @Failure 403 {object} ErrorResponse "Sem perfil de fiscalização"
// @Failure 404 {object} ErrorResponse "A pessoa não tem equipamento ativo"
// @Failure 500 {object} ErrorResponse "Erro interno"
// @Failure 503 {object} ErrorResponse "Serviço de autorização indisponível"
// @Failure 504 {object} ErrorResponse "Tempo esgotado"
// @Router /mobilidade/inspection/people/{cpf} [get]
func GetInspectionPerson(c *gin.Context) {
	cpf := c.Param("cpf")
	if !utils.ValidateCPF(cpf) {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid CPF format"})
		return
	}
	cpf = utils.NormalizeCPF(cpf)

	if services.VehicleInspectionServiceInstance == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Inspection service unavailable"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), inspectionRequestTimeout)
	defer cancel()

	result, err := services.VehicleInspectionServiceInstance.GetPerson(ctx, cpf)
	found := err == nil
	if err != nil && !errors.Is(err, services.ErrInspectionPersonNotFound) {
		mapInspectionError(c, err)
		return
	}

	// The read is audited whether or not the person has equipment: the lookup of a
	// citizen's data is what must leave a trace.
	meta := map[string]string{"operation": "inspection_person", "found": strconv.FormatBool(found)}
	if found {
		meta["vehicles"] = strconv.Itoa(len(result.Vehicles))
	}
	auditInspectionRead(c, cpf, utils.AuditResourceMobilidadeInspection, cpf, meta)

	if !found {
		c.JSON(http.StatusNotFound, ErrorResponse{Error: "Person has no active vehicle"})
		return
	}
	c.JSON(http.StatusOK, result)
}

// SearchInspectionVehiclesBySerial godoc
// @Summary Consultar equipamentos pelo número de série (fiscalização SEOP)
// @Description Para os agentes da SEOP. Busca exata pelo número de série, normalizado (maiúsculas, só letras e dígitos: "ab-123" e "AB123" são o mesmo equipamento). Retorna todos os cadastros ativos com o proprietário, o histórico de cadastros excluídos e o nível de alerta de duplicidade (high, medium, info, none). O alerta é um indício a conferir (revenda sem baixa, erro de digitação ou possível furto), não uma prova. Número sem cadastro retorna 200 com a lista vazia. Cada consulta é registrada na auditoria.
// @Tags mobilidade
// @Accept json
// @Produce json
// @Param serial_number query string true "Número de série (4 a 40 caracteres: letras, dígitos e hífen)" minLength(4) maxLength(40)
// @Security BearerAuth
// @Success 200 {object} models.InspectionSerialResponse "Cadastros do número de série"
// @Failure 400 {object} ErrorResponse "Número de série inválido"
// @Failure 401 {object} ErrorResponse "Não autenticado"
// @Failure 403 {object} ErrorResponse "Sem perfil de fiscalização"
// @Failure 500 {object} ErrorResponse "Erro interno"
// @Failure 503 {object} ErrorResponse "Serviço de autorização indisponível"
// @Failure 504 {object} ErrorResponse "Tempo esgotado"
// @Router /mobilidade/inspection/vehicles [get]
func SearchInspectionVehiclesBySerial(c *gin.Context) {
	if services.VehicleInspectionServiceInstance == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "Inspection service unavailable"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), inspectionRequestTimeout)
	defer cancel()

	result, err := services.VehicleInspectionServiceInstance.SearchBySerial(ctx, c.Query("serial_number"))
	if err != nil {
		mapInspectionError(c, err)
		return
	}

	// One audit event per person whose data is shown (owners of the active
	// registrations and of the history), so "who looked at my data" is answerable.
	// Without records there is nobody to attach the event to: it goes on the agent.
	seen := map[string]struct{}{}
	audited := false
	record := func(cpf string, meta map[string]string) {
		if _, ok := seen[cpf]; ok {
			return
		}
		seen[cpf] = struct{}{}
		audited = true
		auditInspectionRead(c, cpf, utils.AuditResourceMobilidadeInspectionSerial, result.SerialNumberNormalized, meta)
	}
	for _, r := range result.Records {
		record(r.Owner.CPF, map[string]string{"operation": "inspection_serial", "alert": string(result.Alert.Level), "owner_of": "active"})
	}
	for _, r := range result.PreviousRecords {
		record(r.Owner.CPF, map[string]string{"operation": "inspection_serial", "alert": string(result.Alert.Level), "owner_of": "previous"})
	}
	if !audited {
		agentCPF, _ := middleware.ExtractCPFFromToken(c)
		auditInspectionRead(c, agentCPF, utils.AuditResourceMobilidadeInspectionSerial, result.SerialNumberNormalized,
			map[string]string{"operation": "inspection_serial", "found": "false"})
	}

	c.JSON(http.StatusOK, result)
}

// auditInspectionRead records a read of a citizen's registrations by an inspection agent.
// subjectCPF is the citizen whose data was read; the agent is the user of the event.
// A failure to write the event is logged and does not block the lookup.
func auditInspectionRead(c *gin.Context, subjectCPF, resource, resourceID string, meta map[string]string) {
	agentCPF, _ := middleware.ExtractCPFFromToken(c)
	auditCtx := utils.GetAuditContextFromGin(c, subjectCPF)
	auditCtx.UserID = agentCPF
	if meta == nil {
		meta = map[string]string{}
	}
	meta["inspector_cpf"] = agentCPF
	if err := utils.LogAuditEvent(c.Request.Context(), auditCtx, utils.AuditActionRead, resource, resourceID, nil, nil, meta); err != nil {
		logging.GetLogger().Error("failed to record mobilidade inspection audit event",
			observability.CPFField(subjectCPF),
			zap.String("resource", resource),
			zap.Error(observability.SafeMongoError(err)))
	}
}

func mapInspectionError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		c.JSON(http.StatusGatewayTimeout, ErrorResponse{Error: "Inspection lookup timed out"})
	case errors.Is(err, context.Canceled):
		// The caller went away; nothing to answer.
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Request canceled"})
	case errors.Is(err, services.ErrInspectionPersonNotFound):
		c.JSON(http.StatusNotFound, ErrorResponse{Error: "Person has no active vehicle"})
	default:
		mapMobilidadeError(c, err)
	}
}
