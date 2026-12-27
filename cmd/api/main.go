package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/handlers"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/prefeitura-rio/app-rmi/internal/middleware"
	"github.com/prefeitura-rio/app-rmi/internal/observability"
	"github.com/prefeitura-rio/app-rmi/internal/services"
	"github.com/prefeitura-rio/app-rmi/internal/utils"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"go.uber.org/zap"

	_ "github.com/prefeitura-rio/app-rmi/docs"
)

// @title API RMI
// @version 1.0
// @description API para gerenciamento de dados de cidadãos do Rio de Janeiro, incluindo autodeclaração de informações e verificação de contato.
// @termsOfService http://swagger.io/terms/

// @contact.name Suporte RMI
// @contact.url http://www.rio.rj.gov.br
// @contact.email suporte@rio.rj.gov.br

// @license.name Apache 2.0
// @license.url http://www.apache.org/licenses/LICENSE-2.0.html

// @host localhost:8080
// @BasePath /v1
// @schemes http https

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Tipo: Bearer token. Exemplo: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...

// @tag.name citizen
// @tag.description Operações relacionadas a cidadãos, incluindo consulta e atualização de dados autodeclarados

// @tag.name mobilidade
// @tag.description Carteira de veículos (bicicleta elétrica, autopropelido, ciclomotor), condutores e catálogo

// @tag.name departments
// @tag.description Operações relacionadas a departamentos/unidades administrativas (UA)

// @tag.name notification-categories
// @tag.description Gerenciamento de categorias de notificação (admin) e listagem pública

// @tag.name notification-preferences
// @tag.description Gerenciamento de preferências de notificação por CPF e telefone

// @tag.name health
// @tag.description Operações de verificação de saúde da API

// @tag.name salesforce
// @tag.description Integração Salesforce Person Account: login sync, webhook inbound (delta em self_declared, sem gravar citizens), proxies CRM e push assíncrono RMI→SF via sync worker

func main() {
	// Initialize logger first
	if err := logging.InitLogger(); err != nil {
		panic(fmt.Sprintf("failed to initialize logger: %v", err))
	}

	// Load configuration
	if err := config.LoadConfig(); err != nil {
		logging.GetLogger().Fatal("failed to load config", zap.Error(err))
	}
	logging.Logger.Info("CORS allowlist configured",
		zap.Strings("origins", config.AppConfig.CORSAllowedOrigins),
		zap.Bool("defaults", slices.Equal(config.AppConfig.CORSAllowedOrigins, config.DefaultCORSAllowedOrigins)),
	)

	// Initialize observability
	observability.InitTracer()
	defer observability.ShutdownTracer()

	// Initialize metrics system
	observability.InitMetrics()
	defer observability.ShutdownMetrics()

	// Initialize database connections
	config.InitMongoDB()
	config.InitRedis()

	// Initialize audit worker for asynchronous audit logging
	// This prevents connection pool exhaustion from audit operations
	utils.InitAuditWorker(config.AppConfig.AuditWorkerCount, config.AppConfig.AuditBufferSize)

	// Initialize verification queue for asynchronous phone verification
	verificationQueue := services.NewVerificationQueue(config.AppConfig.VerificationWorkerCount, config.AppConfig.VerificationQueueSize)

	// Initialize performance monitor
	_ = services.GetGlobalMonitor()

	// Initialize services
	phoneMappingService := services.NewPhoneMappingService(observability.Logger())
	configService := services.NewConfigService()
	betaGroupService := services.NewBetaGroupService(observability.Logger())

	// Initialize address service for maintenance request addresses
	services.InitAddressService()

	// Initialize avatar service for profile pictures
	services.InitAvatarService()

	// Initialize legal entity service for Pessoa Jurídica queries
	services.InitLegalEntityService()

	// Initialize pet service for pets queries
	services.InitPetService()

	// Initialize Mobilidade (vehicles / conductors / catalog)
	services.InitVehicleService()
	services.InitVehicleConductorService()
	services.InitVehicleInspectionService()
	services.InitMobilidadeCatalogService()
	if config.AppConfig.HeimdallBaseURL == "" {
		observability.Logger().Warn("HEIMDALL_BASE_URL is not set: the Mobilidade inspection routes (/v1/mobilidade/inspection) only accept callers with RMI admin privileges in the JWT")
	}

	// Initialize department service for department/UA queries
	services.InitDepartmentService()

	services.InitCPFSecretariaService()

	// Initialize CF rate limiter for CF lookup requests
	services.InitCFRateLimiter(config.AppConfig.CFLookupGlobalRateLimit, observability.Logger())

	// Initialize CF lookup service for automatic Clínica da Família lookup
	services.InitCFLookupService()

	// Owner view of the public SGRC lookup by protocol needs a locally verified JWT
	jwtVerifier := middleware.NewJWTVerifier(config.AppConfig.JWTIssuerURL, nil)
	handlers.SetMaintenanceRequestJWTVerifier(jwtVerifier)
	if jwtVerifier == nil {
		observability.Logger().Warn("JWT_ISSUER_URL not set: GET /v1/maintenance-request/{protocolo} serves only the public view")
	} else {
		observability.Logger().Info("JWT verifier enabled for public maintenance-request owner view",
			zap.String("jwt_issuer_host", jwtIssuerHost(config.AppConfig.JWTIssuerURL)),
		)
	}
	observability.Logger().Info("maintenance request read source selected",
		zap.String("source", config.AppConfig.ActiveMaintenanceRequestSource()),
		zap.Bool("sgrc_enabled", config.AppConfig.MaintenanceRequestSGRCEnabled),
		zap.Bool("jwt_verifier_enabled", jwtVerifier != nil),
	)

	// Initialize handlers
	phoneHandlers := handlers.NewPhoneHandlers(observability.Logger(), phoneMappingService, configService)
	betaGroupHandlers := handlers.NewBetaGroupHandlers(observability.Logger(), betaGroupService)
	notificationCategoryHandlers := handlers.NewNotificationCategoryHandlers(observability.Logger())
	notificationPreferencesHandlers := handlers.NewNotificationPreferencesHandlers(observability.Logger())

	// Initialize CNAE service and handlers
	cnaeService := services.NewCNAEService(config.MongoDB, observability.Logger())
	cnaeHandlers := handlers.NewCNAEHandlers(cnaeService, observability.Logger())

	// Initialize Bairro service and handlers
	bairroService := services.NewBairroService(config.MongoDB, observability.Logger())
	bairroHandlers := handlers.NewBairroHandlers(bairroService, observability.Logger())

	// Set Gin mode to reduce verbose route logging
	gin.SetMode(gin.ReleaseMode)

	// Create router with middleware
	router := gin.New()
	router.Use(
		middleware.Recovery(), // gin.Recovery() would dump the raw request (path with CPF/phone) to stderr
		middleware.RequestID(),
		middleware.RequestTiming(), // Add comprehensive timing middleware
		middleware.RequestLogger(),
		middleware.RequestTracker(),
		middleware.AuditMiddleware(), // Automatic audit logging for all write operations
		middleware.CORS(config.AppConfig.CORSAllowedOrigins),
	)

	// Metrics endpoint
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))

	// API v1 routes
	v1 := router.Group("/v1")
	{
		// Health check endpoint (no auth required)
		v1.GET("/health", handlers.HealthCheck)

		// Login sync orchestrator (Bearer JWT → Salesforce Person Account)
		auth := v1.Group("/auth")
		auth.Use(middleware.AuthMiddleware())
		{
			auth.GET("/validate", handlers.ValidateAuth)
		}

		// Metrics endpoint (no auth required) - for Prometheus scraping
		v1.GET("/metrics", handlers.MetricsHandler)

		// Memory endpoints (require auth)
		memory := v1.Group("/memory")
		memory.Use(middleware.AuthMiddleware())
		{
			memory.GET("/:phone_number", handlers.GetMemoryList)
			memory.GET("/:phone_number/:memory_name", handlers.GetMemoryByName)
			memory.POST("/:phone_number", handlers.CreateMemory)
			memory.PUT("/:phone_number", handlers.UpdateMemory)
			memory.DELETE("/:phone_number/:memory_name", handlers.DeleteMemory)
		}

		// Citizen endpoints (require auth)
		citizen := v1.Group("/citizen")
		citizen.Use(middleware.AuthMiddleware())
		{
			// Endpoints that require own CPF access
			citizen.GET("/:cpf", middleware.RequireOwnCPF(), handlers.GetCitizenData)
			citizen.GET("/:cpf/wallet", middleware.RequireOwnCPF(), handlers.GetCitizenWallet)
			citizen.GET("/:cpf/maintenance-request", middleware.RequireOwnCPF(), handlers.GetMaintenanceRequests)
			citizen.PUT("/:cpf/address", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredAddress)
			citizen.PUT("/:cpf/phone", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredPhone)
			citizen.PUT("/:cpf/email", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredEmail)
			citizen.PUT("/:cpf/ethnicity", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredRaca)
			citizen.PUT("/:cpf/exhibition-name", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredNomeExibicao)
			citizen.PUT("/:cpf/gender", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredGenero)
			citizen.PUT("/:cpf/family-income", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredRendaFamiliar)
			citizen.PUT("/:cpf/education", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredEscolaridade)
			citizen.PUT("/:cpf/disability", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredDeficiencia)
			citizen.PUT("/:cpf/birth-date", middleware.RequireOwnCPF(), handlers.UpdateSelfDeclaredBirthDate)
			citizen.GET("/:cpf/firstlogin", middleware.RequireOwnCPF(), handlers.GetFirstLogin)
			citizen.PUT("/:cpf/firstlogin", middleware.RequireOwnCPF(), handlers.UpdateFirstLogin)
			citizen.GET("/:cpf/optin", middleware.RequireOwnCPF(), handlers.GetOptIn)
			citizen.PUT("/:cpf/optin", middleware.RequireOwnCPF(), handlers.UpdateOptIn)
			citizen.POST("/:cpf/phone/validate", middleware.RequireOwnCPF(), handlers.ValidatePhoneVerification)
			citizen.GET("/:cpf/legal-entities", middleware.RequireOwnCPF(), handlers.GetLegalEntities)
			registerPetRoutes(citizen, petRouteHandlers{
				List:     handlers.GetPets,
				Register: handlers.RegisterPet,
				Get:      handlers.GetPet,
				Stats:    handlers.GetPetStats,
				Update:   handlers.UpdatePet,
				Delete:   handlers.DeletePet,
			})

			// Mobilidade vehicles
			citizen.GET("/:cpf/vehicles", middleware.RequireOwnCPF(), handlers.GetVehicles)
			citizen.POST("/:cpf/vehicles", middleware.RequireOwnCPF(), handlers.CreateVehicle)
			citizen.GET("/:cpf/vehicles/:vehicle_id", middleware.RequireOwnCPF(), handlers.GetVehicle)
			citizen.PATCH("/:cpf/vehicles/:vehicle_id", middleware.RequireOwnCPF(), handlers.UpdateVehicle)
			citizen.DELETE("/:cpf/vehicles/:vehicle_id", middleware.RequireOwnCPF(), handlers.DeleteVehicle)
			citizen.GET("/:cpf/vehicle-invitations", middleware.RequireOwnCPF(), handlers.GetVehicleInvitations)
			citizen.PATCH("/:cpf/vehicle-invitations/:conductor_id", middleware.RequireOwnCPF(), handlers.RespondVehicleInvitation)
			citizen.GET("/:cpf/vehicles/:vehicle_id/conductors", middleware.RequireOwnCPF(), handlers.GetVehicleConductors)
			citizen.POST("/:cpf/vehicles/:vehicle_id/conductors", middleware.RequireOwnCPF(), handlers.InviteVehicleConductor)
			citizen.DELETE("/:cpf/vehicles/:vehicle_id/conductors/:conductor_id", middleware.RequireOwnCPF(), handlers.RemoveVehicleConductor)

			// Avatar endpoints
			citizen.GET("/:cpf/avatar", middleware.RequireOwnCPF(), handlers.GetUserAvatar)
			citizen.PUT("/:cpf/avatar", middleware.RequireOwnCPF(), handlers.UpdateUserAvatar)
		}

		// Mobilidade catalog (authenticated read-only)
		mobilidade := v1.Group("/mobilidade")
		mobilidade.Use(middleware.AuthMiddleware())
		{
			mobilidade.GET("/vehicle-brands", handlers.GetMobilidadeVehicleBrands)
			mobilidade.GET("/vehicle-models", handlers.GetMobilidadeVehicleModels)
			mobilidade.GET("/vehicle-colors", handlers.GetMobilidadeVehicleColors)
		}

		// Mobilidade inspection (SEOP agents: admin, superadmin, cadmicro:admin, cadmicro:editor in Heimdall).
		// Reads registrations of any citizen, so every call is audited by the handlers.
		mobilidadeInspection := v1.Group("/mobilidade/inspection")
		mobilidadeInspection.Use(middleware.AuthMiddleware(), middleware.RequireMobilidadeInspector())
		{
			mobilidadeInspection.GET("/people/:cpf", handlers.GetInspectionPerson)
			mobilidadeInspection.GET("/vehicles", handlers.SearchInspectionVehiclesBySerial)
		}

		// Mobilidade catalog admin (protected)
		adminMobilidade := v1.Group("/admin/mobilidade")
		adminMobilidade.Use(middleware.AuthMiddleware(), middleware.RequireAdmin())
		{
			adminMobilidade.GET("/vehicle-brands", handlers.AdminListMobilidadeVehicleBrands)
			adminMobilidade.POST("/vehicle-brands", handlers.CreateMobilidadeVehicleBrand)
			adminMobilidade.PATCH("/vehicle-brands/:brand_id", handlers.UpdateMobilidadeVehicleBrand)
			adminMobilidade.DELETE("/vehicle-brands/:brand_id", handlers.DeleteMobilidadeVehicleBrand)

			adminMobilidade.GET("/vehicle-models", handlers.AdminListMobilidadeVehicleModels)
			adminMobilidade.POST("/vehicle-models", handlers.CreateMobilidadeVehicleModel)
			adminMobilidade.PATCH("/vehicle-models/:model_id", handlers.UpdateMobilidadeVehicleModel)
			adminMobilidade.DELETE("/vehicle-models/:model_id", handlers.DeleteMobilidadeVehicleModel)
		}

		// Public citizen endpoints (no auth required)
		public := v1.Group("/citizen")
		{
			public.GET("/ethnicity/options", handlers.GetEthnicityOptions)
			public.GET("/gender/options", handlers.GetGenderOptions)
			public.GET("/family-income/options", handlers.GetFamilyIncomeOptions)
			public.GET("/education/options", handlers.GetEducationOptions)
			public.GET("/disability/options", handlers.GetDisabilityOptions)
		}

		// Public SGRC lookup by protocol (optional JWT, verified locally, unlocks the owner view)
		v1.GET("/maintenance-request/:protocolo", handlers.GetMaintenanceRequestByProtocolo)

		// Salesforce inbound webhook (Keycloak JWT from SF client — azp allowlist)
		webhooks := v1.Group("/webhooks")
		webhooks.Use(middleware.AuthMiddleware(), middleware.RequireSalesforceWebhookClient())
		{
			webhooks.POST("/salesforce/cidadao", handlers.HandleSalesforceCidadaoWebhook)
		}

		// Salesforce CRM proxies (user JWT forwarded to SF; additive — does not alter /citizen behavior)
		sf := v1.Group("/salesforce")
		sf.Use(middleware.AuthMiddleware())
		{
			sf.PATCH("/cidadao/:cpf/consentimento", middleware.RequireOwnCPF(), handlers.PatchSalesforceConsentimento)
			sf.GET("/cidadao/:cpf/exportar", middleware.RequireOwnCPF(), handlers.ExportSalesforceCidadao)
			sf.POST("/cidadao/:cpf/anonimizar", middleware.RequireOwnCPF(), handlers.AnonimizarSalesforceCidadao)
			sf.GET("/anonimizacao/:numeroSolicitacao", handlers.GetSalesforceAnonimizacao)
			sf.GET("/chamados", handlers.ListSalesforceChamados)
			sf.GET("/chamados/:protocolo", handlers.GetSalesforceChamado)
		}

		// Public avatar endpoints (no auth required)
		avatars := v1.Group("/avatars")
		{
			avatars.GET("", handlers.ListAvatars) // Public avatar listing with pagination
		}

		// Admin-only avatar management endpoints
		avatarAdmin := v1.Group("/avatars")
		avatarAdmin.Use(middleware.AuthMiddleware(), middleware.RequireAdmin())
		{
			avatarAdmin.POST("", handlers.CreateAvatar)       // Create new avatar
			avatarAdmin.DELETE("/:id", handlers.DeleteAvatar) // Delete avatar
		}

		// Phone status and contact validation routes (protected)
		registerPhoneLookupRoutes(v1, phoneLookupHandlers{
			PhoneStatus:   phoneHandlers.GetPhoneStatus,
			BetaStatus:    betaGroupHandlers.GetBetaStatus,
			ValidatePhone: handlers.ValidatePhoneNumber,
			ValidateEmail: handlers.ValidateEmailAddress,
		})

		// Phone routes (protected)
		protectedPhoneGroup := v1.Group("/phone")
		protectedPhoneGroup.Use(middleware.AuthMiddleware())
		{
			protectedPhoneGroup.GET("/:phone_number/citizen", phoneHandlers.GetCitizenByPhone)
			protectedPhoneGroup.POST("/:phone_number/validate-registration", phoneHandlers.ValidateRegistration)
			protectedPhoneGroup.POST("/:phone_number/opt-in", phoneHandlers.OptIn)
			protectedPhoneGroup.POST("/:phone_number/opt-out", phoneHandlers.OptOut)
			protectedPhoneGroup.POST("/:phone_number/reject-registration", phoneHandlers.RejectRegistration)
			protectedPhoneGroup.POST("/:phone_number/bind", phoneHandlers.BindPhoneToCPF)
			protectedPhoneGroup.POST("/:phone_number/quarantine", phoneHandlers.QuarantinePhone)
			protectedPhoneGroup.DELETE("/:phone_number/quarantine", phoneHandlers.ReleaseQuarantine)
		}

		// Admin routes
		adminGroup := v1.Group("/admin")
		adminGroup.Use(middleware.AuthMiddleware(), middleware.RequireAdmin())
		{
			adminGroup.GET("/phone/quarantined", phoneHandlers.GetQuarantinedPhones)
			adminGroup.GET("/phone/quarantine/stats", phoneHandlers.GetQuarantineStats)

			// Beta group management
			adminGroup.GET("/beta/groups", betaGroupHandlers.ListGroups)
			adminGroup.POST("/beta/groups", betaGroupHandlers.CreateGroup)
			adminGroup.GET("/beta/groups/:group_id", betaGroupHandlers.GetGroup)
			adminGroup.PUT("/beta/groups/:group_id", betaGroupHandlers.UpdateGroup)
			adminGroup.DELETE("/beta/groups/:group_id", betaGroupHandlers.DeleteGroup)

			// Beta whitelist management
			adminGroup.GET("/beta/whitelist", betaGroupHandlers.ListWhitelistedPhones)
			adminGroup.POST("/beta/whitelist/:phone_number", betaGroupHandlers.AddToWhitelist)
			adminGroup.DELETE("/beta/whitelist/:phone_number", betaGroupHandlers.RemoveFromWhitelist)
			adminGroup.POST("/beta/whitelist/bulk-add", betaGroupHandlers.BulkAddToWhitelist)
			adminGroup.POST("/beta/whitelist/bulk-remove", betaGroupHandlers.BulkRemoveFromWhitelist)
			adminGroup.POST("/beta/whitelist/bulk-move", betaGroupHandlers.BulkMoveWhitelist)

			// Cache management
			adminGroup.POST("/cache/read", handlers.ReadCacheKey)

			adminGroup.GET("/cpf-secretaria/:cpf", handlers.AdminListCPFSecretaria)
			adminGroup.POST("/cpf-secretaria/:cpf", handlers.AdminAddCPFSecretaria)
			adminGroup.DELETE("/cpf-secretaria/:cpf/:cd_ua", handlers.AdminRemoveCPFSecretaria)
		}

		cpfSecretariaGroup := v1.Group("/cpf-secretaria")
		cpfSecretariaGroup.Use(middleware.AuthMiddleware())
		{
			// RequireOwnCPF: own CPF, admin, or azp in TRUSTED_SERVICE_CLIENTS (app-go-api service account).
			cpfSecretariaGroup.GET("/:cpf", middleware.RequireOwnCPF(), handlers.GetCPFSecretarias)
		}

		// Config routes (public)
		configGroup := v1.Group("/config")
		{
			configGroup.GET("/channels", phoneHandlers.GetAvailableChannels)
			configGroup.GET("/opt-out-reasons", phoneHandlers.GetOptOutReasons)
		}

		// Department routes (public)
		departments := v1.Group("/departments")
		{
			departments.GET("", handlers.ListDepartments)
			departments.GET("/:cd_ua", handlers.GetDepartment)
		}

		// CNAE routes (public)
		cnaes := v1.Group("/cnaes")
		{
			cnaes.GET("", cnaeHandlers.ListCNAEs)
		}

		// Bairro routes (public)
		bairros := v1.Group("/bairros")
		{
			bairros.GET("", bairroHandlers.ListBairros)
		}

		// Legal entity routes (protected)
		legalEntity := v1.Group("/legal-entity")
		legalEntity.Use(middleware.AuthMiddleware())
		{
			legalEntity.GET("/:cnpj", handlers.GetLegalEntityByCNPJ)
		}

		// Notification category routes (public)
		notificationCategories := v1.Group("/notification-categories")
		{
			notificationCategories.GET("", notificationCategoryHandlers.ListCategories)
		}

		// Admin notification category routes (protected)
		adminNotificationCategories := v1.Group("/admin/notification-categories")
		adminNotificationCategories.Use(middleware.AuthMiddleware(), middleware.RequireAdmin())
		{
			adminNotificationCategories.POST("", notificationCategoryHandlers.CreateCategory)
			adminNotificationCategories.PUT("/:category_id", notificationCategoryHandlers.UpdateCategory)
			adminNotificationCategories.DELETE("/:category_id", notificationCategoryHandlers.DeleteCategory)
		}

		// Citizen notification preferences routes (protected)
		citizenPreferences := v1.Group("/citizen/:cpf/notification-preferences")
		citizenPreferences.Use(middleware.AuthMiddleware(), middleware.RequireOwnCPF())
		{
			citizenPreferences.GET("", notificationPreferencesHandlers.GetCitizenPreferences)
			citizenPreferences.PUT("", notificationPreferencesHandlers.UpdateCitizenPreferences)
			citizenPreferences.PATCH("/categories/:category_id", notificationPreferencesHandlers.UpdateCitizenCategoryPreference)
		}

		// Phone notification preferences routes (admin only)
		phonePreferences := v1.Group("/phone/:phone_number/notification-preferences")
		phonePreferences.Use(middleware.AuthMiddleware(), middleware.RequireAdmin())
		{
			phonePreferences.GET("", notificationPreferencesHandlers.GetPhonePreferences)
			phonePreferences.PUT("", notificationPreferencesHandlers.UpdatePhonePreferences)
			phonePreferences.PATCH("/categories/:category_id", notificationPreferencesHandlers.UpdatePhoneCategoryPreference)
		}
	}

	// Swagger documentation
	router.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))

	// Create server with timeouts
	srv := &http.Server{
		Addr:         fmt.Sprintf(":%d", config.AppConfig.Port),
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Start server in a goroutine
	go func() {
		logging.GetLogger().Info("starting server",
			zap.Int("port", config.AppConfig.Port),
			zap.String("environment", config.AppConfig.Environment),
		)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logging.GetLogger().Fatal("failed to start server", zap.Error(err))
		}
	}()

	// Wait for interrupt signal to gracefully shutdown the server
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	// Create a deadline for server shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Attempt graceful shutdown
	if err := srv.Shutdown(ctx); err != nil {
		logging.GetLogger().Fatal("server forced to shutdown", zap.Error(err))
	}

	// Stop audit worker gracefully
	if utils.GetAuditWorker() != nil {
		utils.GetAuditWorker().Stop()
	}

	// Stop verification queue gracefully
	if verificationQueue != nil {
		verificationQueue.Stop()
	}

	logging.GetLogger().Info("server exiting")
}

// phoneLookupHandlers are the handlers of the phone status and contact validation routes.
type phoneLookupHandlers struct {
	PhoneStatus   gin.HandlerFunc
	BetaStatus    gin.HandlerFunc
	ValidatePhone gin.HandlerFunc
	ValidateEmail gin.HandlerFunc
}

// jwtIssuerHost returns host[/path] of the Keycloak issuer for startup logs (no query/fragment).
func jwtIssuerHost(issuer string) string {
	u, err := url.Parse(strings.TrimSpace(issuer))
	if err != nil || u.Host == "" {
		return "(unparseable)"
	}
	return u.Host + strings.TrimRight(u.Path, "/")
}

// petRouteHandlers are the handlers of the citizen pet routes.
type petRouteHandlers struct {
	List     gin.HandlerFunc
	Register gin.HandlerFunc
	Get      gin.HandlerFunc
	Stats    gin.HandlerFunc
	Update   gin.HandlerFunc
	Delete   gin.HandlerFunc
}

// registerPetRoutes registers the pet routes under the authenticated citizen group.
// Every one of them requires the CPF of the path to be the caller's (RequireOwnCPF).
func registerPetRoutes(citizen *gin.RouterGroup, h petRouteHandlers) {
	citizen.GET("/:cpf/pets", middleware.RequireOwnCPF(), h.List)
	citizen.POST("/:cpf/pets", middleware.RequireOwnCPF(), h.Register)
	citizen.GET("/:cpf/pets/:pet_id", middleware.RequireOwnCPF(), h.Get)
	citizen.PATCH("/:cpf/pets/:pet_id", middleware.RequireOwnCPF(), h.Update)
	citizen.DELETE("/:cpf/pets/:pet_id", middleware.RequireOwnCPF(), h.Delete)
	citizen.GET("/:cpf/pets/stats", middleware.RequireOwnCPF(), h.Stats)
}

// registerPhoneLookupRoutes registers GET /phone/:phone_number/status,
// GET /phone/:phone_number/beta-status, POST /validate/phone and POST /validate/email.
// They require a JWT (AuthMiddleware), as the gateway already does: without login,
// /phone/:phone_number/status would tell about any number whether it is bound to a
// CPF, opted in or quarantined.
func registerPhoneLookupRoutes(v1 *gin.RouterGroup, h phoneLookupHandlers) {
	validationGroup := v1.Group("/validate")
	validationGroup.Use(middleware.AuthMiddleware())
	{
		validationGroup.POST("/phone", h.ValidatePhone)
		validationGroup.POST("/email", h.ValidateEmail)
	}

	phoneGroup := v1.Group("/phone")
	phoneGroup.Use(middleware.AuthMiddleware())
	{
		phoneGroup.GET("/:phone_number/status", h.PhoneStatus)
		phoneGroup.GET("/:phone_number/beta-status", h.BetaStatus)
	}
}
