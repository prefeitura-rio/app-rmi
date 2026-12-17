package config

import (
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// VerificationProviderWetalkie routes OTP dispatch through the legacy Wetalkie HSM API.
	VerificationProviderWetalkie = "wetalkie"
	// VerificationProviderSalesforce routes OTP dispatch through the Salesforce Marketing Cloud OTT API.
	VerificationProviderSalesforce = "salesforce"
)

// DefaultCORSAllowedOrigins are the browser Origins of the known frontends
// (Superapp/pref.rio and the internal portal, production and staging) allowed
// when CORS_ALLOWED_ORIGINS is unset or blank.
var DefaultCORSAllowedOrigins = []string{
	"https://pref.rio",
	"https://admin.pref.rio",
	"https://staging.app.dados.rio",
	"https://admin.staging.app.dados.rio",
}

// Config holds all configuration values
type Config struct {
	// Server configuration
	Port        int    `json:"port"`
	Environment string `json:"environment"`
	// CORSAllowedOrigins is the allowlist of browser Origins (scheme+host[+port])
	// that may receive Access-Control-* headers. CORS_ALLOWED_ORIGINS
	// (comma-separated) replaces DefaultCORSAllowedOrigins; unset or blank keeps
	// the defaults.
	CORSAllowedOrigins []string `json:"cors_allowed_origins"`

	// MongoDB configuration
	MongoURI      string `json:"mongo_uri"`
	MongoDatabase string `json:"mongo_database"`

	// Redis configuration
	RedisURI      string        `json:"redis_uri"`
	RedisPassword string        `json:"redis_password"`
	RedisDB       int           `json:"redis_db"`
	RedisTTL      time.Duration `json:"redis_ttl"`

	// Redis Cluster configuration (for production clustered setup)
	RedisClusterEnabled  bool     `json:"redis_cluster_enabled"`
	RedisClusterAddrs    []string `json:"redis_cluster_addrs"`
	RedisClusterPassword string   `json:"redis_cluster_password"`

	// Redis connection pool configuration
	RedisPoolSize     int           `json:"redis_pool_size"`
	RedisMinIdleConns int           `json:"redis_min_idle_conns"`
	RedisDialTimeout  time.Duration `json:"redis_dial_timeout"`
	RedisReadTimeout  time.Duration `json:"redis_read_timeout"`
	RedisWriteTimeout time.Duration `json:"redis_write_timeout"`
	RedisPoolTimeout  time.Duration `json:"redis_pool_timeout"`

	// Collection names
	CitizenCollection                string `json:"mongo_citizen_collection"`
	SelfDeclaredCollection           string `json:"mongo_self_declared_collection"`
	PhoneVerificationCollection      string `json:"mongo_phone_verification_collection"`
	UserConfigCollection             string `json:"mongo_user_config_collection"`
	MaintenanceRequestCollection     string `json:"mongo_maintenance_request_collection"`
	MaintenanceRequestSGRCCollection string `json:"mongo_maintenance_request_sgrc_collection"`
	// MaintenanceRequestSGRCEnabled selects the SGRC historical collection for reads when true.
	// Loaded once at process start (never from client input). Default false keeps the legacy collection.
	MaintenanceRequestSGRCEnabled  bool   `json:"mongodb_maintenance_request_sgrc_enabled"`
	PhoneMappingCollection         string `json:"mongo_phone_mapping_collection"`
	OptInHistoryCollection         string `json:"mongo_opt_in_history_collection"`
	BetaGroupCollection            string `json:"mongo_beta_group_collection"`
	AuditLogsCollection            string `json:"mongo_audit_logs_collection"`
	BairroCollection               string `json:"mongo_bairro_collection"`
	LogradouroCollection           string `json:"mongo_logradouro_collection"`
	AvatarsCollection              string `json:"mongo_avatars_collection"`
	LegalEntityCollection          string `json:"mongo_legal_entity_collection"`
	PetCollection                  string `json:"mongo_pet_collection"`
	PetsSelfRegisteredCollection   string `json:"mongo_pets_self_registered_collection"`
	ChatMemoryCollection           string `json:"mongo_chat_memory_collection"`
	DepartmentCollection           string `json:"mongo_department_collection"`
	NotificationCategoryCollection string `json:"mongo_notification_category_collection"`
	CNAECollection                 string `json:"mongo_cnae_collection"`
	CPFSecretariaCollection        string `json:"mongo_cpf_secretaria_collection"`
	MobilidadeVehicleCollection    string `json:"mongo_mobilidade_vehicle_collection"`
	MobilidadeConductorCollection  string `json:"mongo_mobilidade_conductor_collection"`
	MobilidadeBrandCollection      string `json:"mongo_mobilidade_brand_collection"`
	MobilidadeModelCollection      string `json:"mongo_mobilidade_model_collection"`

	// Data Relay (transactional email / mailman)
	DataRelayBaseURL string        `json:"data_relay_base_url"`
	DataRelayAPIKey  string        `json:"data_relay_api_key"`
	DataRelayTimeout time.Duration `json:"data_relay_timeout"`

	// Salesforce CRM (Person Account sync) — optional; JWT-only auth (no OAuth)
	SalesforceBaseURL string        `json:"salesforce_base_url"`
	SalesforceTimeout time.Duration `json:"salesforce_timeout"`
	// SalesforceWebhookClients are Keycloak client_ids (azp) allowed to call the SF→RMI webhook.
	SalesforceWebhookClients []string `json:"salesforce_webhook_clients"`
	// SyncJobBearerEncryptionKey is a 32-byte AES-256 key used to seal JWTs on Redis sync jobs.
	SyncJobBearerEncryptionKey []byte `json:"-"`

	// JWTIssuerURL is the Keycloak realm issuer whose JWKS verifies tokens on public routes
	// (empty disables the owner view of GET /v1/maintenance-request/{protocolo}).
	JWTIssuerURL string `json:"jwt_issuer_url"`

	// Phone verification configuration
	PhoneVerificationTTL time.Duration `json:"phone_verification_ttl"`
	PhoneQuarantineTTL   time.Duration `json:"phone_quarantine_ttl"` // 6 months
	BetaStatusCacheTTL   time.Duration `json:"beta_status_cache_ttl"`

	// Self-declared data configuration
	SelfDeclaredOutdatedThreshold time.Duration `json:"self_declared_outdated_threshold"` // Time after which self-declared data is considered outdated (default: 180 days)

	// Address building configuration
	AddressCacheTTL time.Duration `json:"address_cache_ttl"`

	// Avatar configuration
	AvatarCacheTTL time.Duration `json:"avatar_cache_ttl"`

	// Notification category configuration
	NotificationCategoryCacheTTL time.Duration `json:"notification_category_cache_ttl"`

	// MCP Server configuration
	MCPServerURL            string        `json:"mcp_server_url"`
	MCPAuthToken            string        `json:"mcp_auth_token"`
	CFLookupEnabled         bool          `json:"cf_lookup_enabled"`
	CFLookupCollection      string        `json:"mongo_cf_lookup_collection"`
	CFLookupCacheTTL        time.Duration `json:"cf_lookup_cache_ttl"`
	CFLookupRateLimit       time.Duration `json:"cf_lookup_rate_limit"`
	CFLookupGlobalRateLimit int           `json:"cf_lookup_global_rate_limit"`
	CFLookupSyncTimeout     time.Duration `json:"cf_lookup_sync_timeout"`
	CFLookupJobTimeout      time.Duration `json:"cf_lookup_job_timeout"`

	// WhatsApp configuration
	WhatsAppEnabled      bool   `json:"whatsapp_enabled"`
	WhatsAppBaseURL      string `json:"whatsapp_base_url"`
	WhatsAppUsername     string `json:"whatsapp_username"`
	WhatsAppPassword     string `json:"whatsapp_password"`
	WhatsAppHSMID        string `json:"whatsapp_hsm_id"`
	WhatsAppCostCenterID string `json:"whatsapp_cost_center_id"`
	WhatsAppCampaignName string `json:"whatsapp_campaign_name"`

	// Verification provider selection (wetalkie | salesforce)
	VerificationProvider string `json:"verification_provider"`

	// Salesforce Marketing Cloud (OTT) configuration
	SFMCEnabled       bool   `json:"sfmc_enabled"`
	SFMCSubdomain     string `json:"sfmc_subdomain"`
	SFMCClientID      string `json:"sfmc_client_id"`
	SFMCClientSecret  string `json:"sfmc_client_secret"`
	SFMCAccountID     string `json:"sfmc_account_id"`
	SFMCDefinitionKey string `json:"sfmc_definition_key"`
	SFMCOTPAttribute  string `json:"sfmc_otp_attribute"`

	// Tracing configuration
	TracingEnabled  bool   `json:"tracing_enabled"`
	TracingEndpoint string `json:"tracing_endpoint"`

	// Audit logging configuration
	AuditLogsEnabled bool `json:"audit_logs_enabled"`

	// Audit worker configuration
	AuditWorkerCount int `json:"audit_worker_count"`
	AuditBufferSize  int `json:"audit_buffer_size"`

	// Verification queue configuration
	VerificationWorkerCount int `json:"verification_worker_count"`
	VerificationQueueSize   int `json:"verification_queue_size"`

	// Database worker configuration
	DBWorkerCount int `json:"db_worker_count"`
	DBBatchSize   int `json:"db_batch_size"`

	// MetricsPort is the port of the sync worker's Prometheus /metrics server (0 disables it).
	MetricsPort int `json:"metrics_port"`

	// Authorization configuration
	AdminGroup            string   `json:"admin_group"`
	TrustedServiceClients []string `json:"trusted_service_clients"`

	// HeimdallBaseURL is the Heimdall API host used to resolve the roles of the
	// caller on the Mobilidade inspection routes (cadmicro:admin / cadmicro:editor).
	// Empty: only callers with RMI admin privileges in the JWT reach those routes.
	HeimdallBaseURL string `json:"heimdall_base_url"`

	// Index maintenance configuration
	IndexMaintenanceInterval time.Duration `json:"index_maintenance_interval"`
}

var (
	AppConfig *Config
)

// LoadConfig loads configuration from environment variables
func LoadConfig() error {
	port, err := strconv.Atoi(getEnvOrDefault("PORT", "8080"))
	if err != nil {
		return fmt.Errorf("invalid PORT: %w", err)
	}

	redisDB, err := strconv.Atoi(getEnvOrDefault("REDIS_DB", "0"))
	if err != nil {
		return fmt.Errorf("invalid REDIS_DB: %w", err)
	}

	redisTTL, err := time.ParseDuration(getEnvOrDefault("REDIS_TTL", "60m"))
	if err != nil {
		return fmt.Errorf("invalid REDIS_TTL: %w", err)
	}

	// Check if MONGODB_CITIZEN_COLLECTION is set
	citizenCollection := os.Getenv("MONGODB_CITIZEN_COLLECTION")
	if citizenCollection == "" {
		return fmt.Errorf("MONGODB_CITIZEN_COLLECTION environment variable is required")
	}

	// Check if MONGODB_MAINTENANCE_REQUEST_COLLECTION is set
	maintenanceRequestCollection := os.Getenv("MONGODB_MAINTENANCE_REQUEST_COLLECTION")
	if maintenanceRequestCollection == "" {
		return fmt.Errorf("MONGODB_MAINTENANCE_REQUEST_COLLECTION environment variable is required")
	}

	// Default keeps boot safe when Infisical has not yet set the key; reads only
	// switch to this collection when MONGODB_MAINTENANCE_REQUEST_SGRC_ENABLED=true.
	maintenanceRequestSGRCCollection := getEnvOrDefault("MONGODB_MAINTENANCE_REQUEST_SGRC_COLLECTION", "maintenance_requests_sgrc")

	maintenanceRequestSGRCEnabled, err := strconv.ParseBool(getEnvOrDefault("MONGODB_MAINTENANCE_REQUEST_SGRC_ENABLED", "false"))
	if err != nil {
		return fmt.Errorf("invalid MONGODB_MAINTENANCE_REQUEST_SGRC_ENABLED value: %w", err)
	}

	// Check if MONGODB_LEGAL_ENTITY_COLLECTION is set
	legalEntityCollection := os.Getenv("MONGODB_LEGAL_ENTITY_COLLECTION")
	if legalEntityCollection == "" {
		return fmt.Errorf("MONGODB_LEGAL_ENTITY_COLLECTION environment variable is required")
	}

	// Check if MONGODB_PET_COLLECTION is set
	petCollection := os.Getenv("MONGODB_PET_COLLECTION")
	if petCollection == "" {
		return fmt.Errorf("MONGODB_PET_COLLECTION environment variable is required")
	}

	// Check if MONGODB_PETS_SELF_REGISTERED_COLLECTION is set
	petsSelfRegisteredCollection := os.Getenv("MONGODB_PETS_SELF_REGISTERED_COLLECTION")
	if petsSelfRegisteredCollection == "" {
		return fmt.Errorf("MONGODB_PETS_SELF_REGISTERED_COLLECTION environment variable is required")
	}

	// Check if MONGODB_CHAT_MEMORY_COLLECTION is set
	chatMemoryCollection := os.Getenv("MONGODB_CHAT_MEMORY_COLLECTION")
	if chatMemoryCollection == "" {
		return fmt.Errorf("MONGODB_CHAT_MEMORY_COLLECTION environment variable is required")
	}

	// Check if MONGODB_DEPARTMENT_COLLECTION is set
	departmentCollection := os.Getenv("MONGODB_DEPARTMENT_COLLECTION")
	if departmentCollection == "" {
		return fmt.Errorf("MONGODB_DEPARTMENT_COLLECTION environment variable is required")
	}

	// Notification category collection with default
	notificationCategoryCollection := getEnvOrDefault("MONGODB_NOTIFICATION_CATEGORY_COLLECTION", "notification_categories")

	// Check if MONGODB_CNAE_COLLECTION is set
	cnaeCollection := os.Getenv("MONGODB_CNAE_COLLECTION")
	if cnaeCollection == "" {
		return fmt.Errorf("MONGODB_CNAE_COLLECTION environment variable is required")
	}

	phoneVerificationTTL, err := time.ParseDuration(getEnvOrDefault("PHONE_VERIFICATION_TTL", "5m"))
	if err != nil {
		return fmt.Errorf("invalid PHONE_VERIFICATION_TTL: %w", err)
	}

	phoneQuarantineTTL, err := time.ParseDuration(getEnvOrDefault("PHONE_QUARANTINE_TTL", "4320h")) // 6 months
	if err != nil {
		return fmt.Errorf("invalid PHONE_QUARANTINE_TTL: %w", err)
	}

	betaStatusCacheTTL, err := time.ParseDuration(getEnvOrDefault("BETA_STATUS_CACHE_TTL", "24h")) // 24 hours
	if err != nil {
		return fmt.Errorf("invalid BETA_STATUS_CACHE_TTL: %w", err)
	}

	selfDeclaredOutdatedThreshold, err := time.ParseDuration(getEnvOrDefault("SELF_DECLARED_OUTDATED_THRESHOLD", "4320h")) // 180 days
	if err != nil {
		return fmt.Errorf("invalid SELF_DECLARED_OUTDATED_THRESHOLD: %w", err)
	}

	addressCacheTTL, err := time.ParseDuration(getEnvOrDefault("ADDRESS_CACHE_TTL", "6h")) // 6 hours
	if err != nil {
		return fmt.Errorf("invalid ADDRESS_CACHE_TTL: %w", err)
	}

	avatarCacheTTL, err := time.ParseDuration(getEnvOrDefault("AVATAR_CACHE_TTL", "1h")) // 1 hour
	if err != nil {
		return fmt.Errorf("invalid AVATAR_CACHE_TTL: %w", err)
	}

	notificationCategoryCacheTTL, err := time.ParseDuration(getEnvOrDefault("NOTIFICATION_CATEGORY_CACHE_TTL", "6h")) // 6 hours
	if err != nil {
		return fmt.Errorf("invalid NOTIFICATION_CATEGORY_CACHE_TTL: %w", err)
	}

	// CF Lookup configuration
	cfLookupEnabled := getEnvOrDefault("CF_LOOKUP_ENABLED", "true") == "true"

	// MCP Server configuration (only required if CF lookup is enabled)
	mcpServerURL := os.Getenv("MCP_SERVER_URL")
	mcpAuthToken := os.Getenv("MCP_AUTH_TOKEN")

	if cfLookupEnabled {
		if mcpServerURL == "" {
			return fmt.Errorf("MCP_SERVER_URL is required when CF_LOOKUP_ENABLED=true")
		}
		if mcpAuthToken == "" {
			return fmt.Errorf("MCP_AUTH_TOKEN is required when CF_LOOKUP_ENABLED=true")
		}
	}

	cfLookupCacheTTL, err := time.ParseDuration(getEnvOrDefault("CF_LOOKUP_CACHE_TTL", "24h")) // 24 hours
	if err != nil {
		return fmt.Errorf("invalid CF_LOOKUP_CACHE_TTL: %w", err)
	}

	cfLookupRateLimit, err := time.ParseDuration(getEnvOrDefault("CF_LOOKUP_RATE_LIMIT", "1h")) // 1 hour
	if err != nil {
		return fmt.Errorf("invalid CF_LOOKUP_RATE_LIMIT: %w", err)
	}

	cfLookupGlobalRateLimit, err := strconv.Atoi(getEnvOrDefault("CF_LOOKUP_GLOBAL_RATE_LIMIT", "100")) // 100 requests per minute
	if err != nil {
		return fmt.Errorf("invalid CF_LOOKUP_GLOBAL_RATE_LIMIT: %w", err)
	}

	cfLookupSyncTimeout, err := time.ParseDuration(getEnvOrDefault("CF_LOOKUP_SYNC_TIMEOUT", "15s")) // 15 seconds for synchronous lookups
	if err != nil {
		return fmt.Errorf("invalid CF_LOOKUP_SYNC_TIMEOUT: %w", err)
	}

	cfLookupJobTimeout, err := time.ParseDuration(getEnvOrDefault("CF_LOOKUP_JOB_TIMEOUT", "90s")) // budget for one background cf_lookup job attempt
	if err != nil {
		return fmt.Errorf("invalid CF_LOOKUP_JOB_TIMEOUT: %w", err)
	}
	if cfLookupJobTimeout <= 0 {
		return fmt.Errorf("invalid CF_LOOKUP_JOB_TIMEOUT: must be positive")
	}

	// WhatsApp configuration
	whatsappEnabled := os.Getenv("WHATSAPP_ENABLED")
	if whatsappEnabled == "" {
		whatsappEnabled = "true" // Default to enabled
	}
	whatsappEnabledBool, err := strconv.ParseBool(whatsappEnabled)
	if err != nil {
		return fmt.Errorf("invalid WHATSAPP_ENABLED value: %w", err)
	}

	whatsappBaseURL := os.Getenv("WHATSAPP_API_BASE_URL")
	if whatsappBaseURL == "" {
		return fmt.Errorf("WHATSAPP_API_BASE_URL is required")
	}

	whatsappUsername := os.Getenv("WHATSAPP_API_USERNAME")
	if whatsappUsername == "" {
		return fmt.Errorf("WHATSAPP_API_USERNAME is required")
	}

	whatsappPassword := os.Getenv("WHATSAPP_API_PASSWORD")
	if whatsappPassword == "" {
		return fmt.Errorf("WHATSAPP_API_PASSWORD is required")
	}

	whatsappHSMID := os.Getenv("WHATSAPP_HSM_ID")
	if whatsappHSMID == "" {
		return fmt.Errorf("WHATSAPP_HSM_ID is required")
	}

	whatsappCostCenterID := os.Getenv("WHATSAPP_COST_CENTER_ID")
	if whatsappCostCenterID == "" {
		return fmt.Errorf("WHATSAPP_COST_CENTER_ID is required")
	}

	whatsappCampaignName := os.Getenv("WHATSAPP_CAMPAIGN_NAME")
	if whatsappCampaignName == "" {
		return fmt.Errorf("WHATSAPP_CAMPAIGN_NAME is required")
	}

	verificationProvider := strings.ToLower(getEnvOrDefault("VERIFICATION_PROVIDER", VerificationProviderWetalkie))
	switch verificationProvider {
	case VerificationProviderWetalkie, VerificationProviderSalesforce:
	default:
		return fmt.Errorf("invalid VERIFICATION_PROVIDER %q: must be %q or %q", verificationProvider, VerificationProviderWetalkie, VerificationProviderSalesforce)
	}

	sfmcEnabled, err := strconv.ParseBool(getEnvOrDefault("SFMC_ENABLED", "true"))
	if err != nil {
		return fmt.Errorf("invalid SFMC_ENABLED value: %w", err)
	}

	sfmcSubdomain := os.Getenv("SFMC_SUBDOMAIN")
	sfmcClientID := os.Getenv("SFMC_CLIENT_ID")
	sfmcClientSecret := os.Getenv("SFMC_CLIENT_SECRET")
	sfmcAccountID := os.Getenv("SFMC_ACCOUNT_ID")
	sfmcDefinitionKey := os.Getenv("SFMC_DEFINITION_KEY")
	sfmcOTPAttribute := getEnvOrDefault("SFMC_OTP_ATTRIBUTE", "codigo_otp")

	// Require SFMC credentials only when Salesforce is active, so Wetalkie deployments boot unchanged.
	if verificationProvider == VerificationProviderSalesforce {
		var missing []string
		if sfmcSubdomain == "" {
			missing = append(missing, "SFMC_SUBDOMAIN")
		}
		if sfmcClientID == "" {
			missing = append(missing, "SFMC_CLIENT_ID")
		}
		if sfmcClientSecret == "" {
			missing = append(missing, "SFMC_CLIENT_SECRET")
		}
		if sfmcAccountID == "" {
			missing = append(missing, "SFMC_ACCOUNT_ID")
		}
		if sfmcDefinitionKey == "" {
			missing = append(missing, "SFMC_DEFINITION_KEY")
		}
		if len(missing) > 0 {
			return fmt.Errorf("VERIFICATION_PROVIDER=salesforce requires: %s", strings.Join(missing, ", "))
		}
	}

	indexMaintenanceInterval, err := time.ParseDuration(getEnvOrDefault("INDEX_MAINTENANCE_INTERVAL", "1h"))
	if err != nil {
		return fmt.Errorf("invalid INDEX_MAINTENANCE_INTERVAL: %w", err)
	}

	bearerKey, err := parseSyncJobBearerEncryptionKey(os.Getenv("SYNC_JOB_BEARER_ENCRYPTION_KEY"))
	if err != nil {
		return fmt.Errorf("invalid SYNC_JOB_BEARER_ENCRYPTION_KEY: %w", err)
	}

	// Redis Cluster configuration
	redisClusterEnabled := getEnvOrDefault("REDIS_CLUSTER_ENABLED", "false") == "true"
	var redisClusterAddrs []string
	if redisClusterEnabled {
		clusterAddrsStr := os.Getenv("REDIS_CLUSTER_ADDRS")
		if clusterAddrsStr != "" {
			redisClusterAddrs = parseCommaSeparatedList(clusterAddrsStr)
		} else {
			return fmt.Errorf("REDIS_CLUSTER_ADDRS is required when REDIS_CLUSTER_ENABLED=true")
		}
	}

	AppConfig = &Config{
		// Server configuration
		Port:               port,
		Environment:        getEnvOrDefault("ENVIRONMENT", "development"),
		CORSAllowedOrigins: corsAllowedOrigins(os.Getenv("CORS_ALLOWED_ORIGINS")),

		// MongoDB configuration
		MongoURI:      getEnvOrDefault("MONGODB_URI", "mongodb://localhost:27017"),
		MongoDatabase: getEnvOrDefault("MONGODB_DATABASE", "rmi"),

		// Redis configuration
		RedisURI:      getEnvOrDefault("REDIS_URI", "localhost:6379"),
		RedisPassword: getEnvOrDefault("REDIS_PASSWORD", ""),
		RedisDB:       redisDB,
		RedisTTL:      redisTTL,

		// Redis Cluster configuration
		RedisClusterEnabled:  redisClusterEnabled,
		RedisClusterAddrs:    redisClusterAddrs,
		RedisClusterPassword: getEnvOrDefault("REDIS_CLUSTER_PASSWORD", ""),

		// Redis connection pool configuration (optimized for cluster)
		RedisPoolSize:     getEnvAsIntOrDefault("REDIS_POOL_SIZE", 200),                    // Increased for cluster
		RedisMinIdleConns: getEnvAsIntOrDefault("REDIS_MIN_IDLE_CONNS", 50),                // Higher baseline
		RedisDialTimeout:  getEnvAsDurationOrDefault("REDIS_DIAL_TIMEOUT", 5*time.Second),  // More time for cluster
		RedisReadTimeout:  getEnvAsDurationOrDefault("REDIS_READ_TIMEOUT", 3*time.Second),  // Increased
		RedisWriteTimeout: getEnvAsDurationOrDefault("REDIS_WRITE_TIMEOUT", 3*time.Second), // Increased
		RedisPoolTimeout:  getEnvAsDurationOrDefault("REDIS_POOL_TIMEOUT", 4*time.Second),  // Longer wait

		// Collection names
		CitizenCollection:                citizenCollection,
		SelfDeclaredCollection:           getEnvOrDefault("MONGODB_SELF_DECLARED_COLLECTION", "self_declared"),
		PhoneVerificationCollection:      getEnvOrDefault("MONGODB_PHONE_VERIFICATION_COLLECTION", "phone_verifications"),
		UserConfigCollection:             getEnvOrDefault("MONGODB_USER_CONFIG_COLLECTION", "user_config"),
		MaintenanceRequestCollection:     maintenanceRequestCollection,
		MaintenanceRequestSGRCCollection: maintenanceRequestSGRCCollection,
		MaintenanceRequestSGRCEnabled:    maintenanceRequestSGRCEnabled,
		PhoneMappingCollection:           getEnvOrDefault("MONGODB_PHONE_MAPPING_COLLECTION", "phone_cpf_mappings"),
		OptInHistoryCollection:           getEnvOrDefault("MONGODB_OPT_IN_HISTORY_COLLECTION", "opt_in_history"),
		BetaGroupCollection:              getEnvOrDefault("MONGODB_BETA_GROUP_COLLECTION", "beta_groups"),
		AuditLogsCollection:              getEnvOrDefault("MONGODB_AUDIT_LOGS_COLLECTION", "audit_logs"),
		BairroCollection:                 getEnvOrDefault("MONGODB_BAIRRO_COLLECTION", "bairro"),
		LogradouroCollection:             getEnvOrDefault("MONGODB_LOGRADOURO_COLLECTION", "logradouro"),
		AvatarsCollection:                getEnvOrDefault("MONGODB_AVATARS_COLLECTION", "avatars"),
		LegalEntityCollection:            legalEntityCollection,
		PetCollection:                    petCollection,
		PetsSelfRegisteredCollection:     petsSelfRegisteredCollection,
		ChatMemoryCollection:             chatMemoryCollection,
		DepartmentCollection:             departmentCollection,
		NotificationCategoryCollection:   notificationCategoryCollection,
		CNAECollection:                   cnaeCollection,
		CPFSecretariaCollection:          getEnvOrDefault("MONGODB_CPF_SECRETARIA_COLLECTION", "cpf_secretaria_mappings"),
		MobilidadeVehicleCollection:      getEnvOrDefault("MONGODB_MOBILIDADE_VEHICLE_COLLECTION", "mobilidade_vehicles"),
		MobilidadeConductorCollection:    getEnvOrDefault("MONGODB_MOBILIDADE_CONDUCTOR_COLLECTION", "mobilidade_vehicle_conductors"),
		MobilidadeBrandCollection:        getEnvOrDefault("MONGODB_MOBILIDADE_BRAND_COLLECTION", "mobilidade_vehicle_brands"),
		MobilidadeModelCollection:        getEnvOrDefault("MONGODB_MOBILIDADE_MODEL_COLLECTION", "mobilidade_vehicle_models"),

		// Data Relay (optional — when unset, invite emails are logged only)
		DataRelayBaseURL: getEnvOrDefault("DATA_RELAY_BASE_URL", ""),
		DataRelayAPIKey:  getEnvOrDefault("DATA_RELAY_API_KEY", ""),
		DataRelayTimeout: getEnvAsDurationOrDefault("DATA_RELAY_TIMEOUT", 30*time.Second),

		// Salesforce CRM (optional — Bearer JWT only; no OAuth client-credentials)
		SalesforceBaseURL:          getEnvOrDefault("SALESFORCE_BASE_URL", ""),
		SalesforceTimeout:          getEnvAsDurationOrDefault("SALESFORCE_TIMEOUT", 30*time.Second),
		SalesforceWebhookClients:   parseCommaSeparatedList(getEnvOrDefault("SALESFORCE_WEBHOOK_CLIENTS", "")),
		JWTIssuerURL:               strings.TrimRight(strings.TrimSpace(getEnvOrDefault("JWT_ISSUER_URL", "")), "/"),
		SyncJobBearerEncryptionKey: bearerKey,

		// Phone verification configuration
		PhoneVerificationTTL:          phoneVerificationTTL,
		PhoneQuarantineTTL:            phoneQuarantineTTL,
		BetaStatusCacheTTL:            betaStatusCacheTTL,
		SelfDeclaredOutdatedThreshold: selfDeclaredOutdatedThreshold,

		// Address building configuration
		AddressCacheTTL: addressCacheTTL,

		// Avatar configuration
		AvatarCacheTTL: avatarCacheTTL,

		// Notification category configuration
		NotificationCategoryCacheTTL: notificationCategoryCacheTTL,

		// MCP Server configuration
		MCPServerURL:            mcpServerURL,
		MCPAuthToken:            mcpAuthToken,
		CFLookupEnabled:         cfLookupEnabled,
		CFLookupCollection:      getEnvOrDefault("MONGODB_CF_LOOKUP_COLLECTION", "cf_lookups"),
		CFLookupCacheTTL:        cfLookupCacheTTL,
		CFLookupRateLimit:       cfLookupRateLimit,
		CFLookupGlobalRateLimit: cfLookupGlobalRateLimit,
		CFLookupSyncTimeout:     cfLookupSyncTimeout,
		CFLookupJobTimeout:      cfLookupJobTimeout,

		// WhatsApp configuration
		WhatsAppEnabled:      whatsappEnabledBool,
		WhatsAppBaseURL:      whatsappBaseURL,
		WhatsAppUsername:     whatsappUsername,
		WhatsAppPassword:     whatsappPassword,
		WhatsAppHSMID:        whatsappHSMID,
		WhatsAppCostCenterID: whatsappCostCenterID,
		WhatsAppCampaignName: whatsappCampaignName,

		VerificationProvider: verificationProvider,

		SFMCEnabled:       sfmcEnabled,
		SFMCSubdomain:     sfmcSubdomain,
		SFMCClientID:      sfmcClientID,
		SFMCClientSecret:  sfmcClientSecret,
		SFMCAccountID:     sfmcAccountID,
		SFMCDefinitionKey: sfmcDefinitionKey,
		SFMCOTPAttribute:  sfmcOTPAttribute,

		// Tracing configuration
		TracingEnabled:  getEnvOrDefault("TRACING_ENABLED", "false") == "true",
		TracingEndpoint: getEnvOrDefault("TRACING_ENDPOINT", "localhost:4317"),

		// Audit logging configuration
		AuditLogsEnabled: getEnvOrDefault("AUDIT_LOGS_ENABLED", "true") == "true",

		// Audit worker configuration
		AuditWorkerCount: getEnvAsIntOrDefault("AUDIT_WORKER_COUNT", 20),
		AuditBufferSize:  getEnvAsIntOrDefault("AUDIT_BUFFER_SIZE", 10000),

		// Verification queue configuration
		VerificationWorkerCount: getEnvAsIntOrDefault("VERIFICATION_WORKER_COUNT", 10),
		VerificationQueueSize:   getEnvAsIntOrDefault("VERIFICATION_QUEUE_SIZE", 5000),

		// Database worker configuration
		DBWorkerCount: getEnvAsIntOrDefault("DB_WORKER_COUNT", 10),
		DBBatchSize:   getEnvAsIntOrDefault("DB_BATCH_SIZE", 100),

		// Sync worker metrics server
		MetricsPort: getEnvAsIntOrDefault("METRICS_PORT", 9090),

		// Authorization configuration
		AdminGroup:            getEnvOrDefault("ADMIN_GROUP", "heimdall-admin"),
		TrustedServiceClients: parseCommaSeparatedList(getEnvOrDefault("TRUSTED_SERVICE_CLIENTS", "")),
		HeimdallBaseURL:       strings.TrimRight(strings.TrimSpace(getEnvOrDefault("HEIMDALL_BASE_URL", "")), "/"),

		// Index maintenance configuration
		IndexMaintenanceInterval: indexMaintenanceInterval,
	}

	return nil
}

// getEnvOrDefault returns environment variable value or default if not set
func getEnvOrDefault(key, defaultValue string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultValue
}

// getEnvAsIntOrDefault returns environment variable value as int or default if not set
func getEnvAsIntOrDefault(key string, defaultValue int) int {
	if value, exists := os.LookupEnv(key); exists {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return defaultValue
}

// getEnvAsDurationOrDefault returns environment variable value as time.Duration or default if not set
func getEnvAsDurationOrDefault(key string, defaultValue time.Duration) time.Duration {
	if value, exists := os.LookupEnv(key); exists {
		if duration, err := time.ParseDuration(value); err == nil {
			return duration
		}
	}
	return defaultValue
}

const syncJobBearerAES256KeySize = 32

// MaintenanceRequestSourceLegacy and MaintenanceRequestSourceSGRC label which collection
// backs maintenance-request reads (logs, metrics, cache keys). Never include PII.
const (
	MaintenanceRequestSourceLegacy = "legacy"
	MaintenanceRequestSourceSGRC   = "sgrc"
)

// ActiveMaintenanceRequestCollection returns the Mongo collection used for maintenance-request
// reads. Selection is fixed at process start from MONGODB_MAINTENANCE_REQUEST_SGRC_ENABLED.
func (c *Config) ActiveMaintenanceRequestCollection() string {
	if c != nil && c.MaintenanceRequestSGRCEnabled {
		return c.MaintenanceRequestSGRCCollection
	}
	if c == nil {
		return ""
	}
	return c.MaintenanceRequestCollection
}

// ActiveMaintenanceRequestSource returns "sgrc" or "legacy" for the active read source.
func (c *Config) ActiveMaintenanceRequestSource() string {
	if c != nil && c.MaintenanceRequestSGRCEnabled {
		return MaintenanceRequestSourceSGRC
	}
	return MaintenanceRequestSourceLegacy
}

// parseSyncJobBearerEncryptionKey accepts a 32-byte AES-256 key as 64 hex characters.
func parseSyncJobBearerEncryptionKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	decoded, err := hex.DecodeString(raw)
	if err != nil || len(decoded) != syncJobBearerAES256KeySize {
		return nil, fmt.Errorf("must be 64 hex characters (32-byte AES-256 key)")
	}
	return decoded, nil
}

// corsAllowedOrigins returns the Origins listed in value, or a copy of
// DefaultCORSAllowedOrigins when value lists none.
func corsAllowedOrigins(value string) []string {
	if origins := parseCommaSeparatedList(value); len(origins) > 0 {
		return origins
	}
	return append([]string(nil), DefaultCORSAllowedOrigins...)
}

// parseCommaSeparatedList parses a comma-separated string into a slice of strings
func parseCommaSeparatedList(value string) []string {
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}
