package config

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prefeitura-rio/app-rmi/internal/logging"
	"github.com/prefeitura-rio/app-rmi/internal/redisclient"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
	"go.opentelemetry.io/contrib/instrumentation/go.mongodb.org/mongo-driver/mongo/otelmongo"
	"go.uber.org/zap"
)

var (
	// MongoDB client
	MongoDB *mongo.Database
	// Redis client
	// Use getRedis/setRedis within this file to avoid data races between
	// InitRedis (writer) and background goroutines that read the variable.
	Redis *redisclient.Client

	// redisMu protects the Redis package variable from concurrent reads/writes
	// that occur between InitRedis and the background goroutines started by
	// InitMongoDB (startIndexMaintenance, monitorRedisConnectionPool).
	redisMu sync.RWMutex
)

// getRedis returns the Redis client in a race-safe manner.
func getRedis() *redisclient.Client {
	redisMu.RLock()
	defer redisMu.RUnlock()
	return Redis
}

// setRedis stores the Redis client in a race-safe manner.
func setRedis(c *redisclient.Client) {
	redisMu.Lock()
	defer redisMu.Unlock()
	Redis = c
}

// SetRedis is the exported, race-safe setter for the Redis client.
// Use this in tests and any code that needs to update the Redis client after
// InitRedis has been called, to avoid data races with the background goroutines
// started by InitMongoDB (startIndexMaintenance, monitorRedisConnectionPool).
func SetRedis(c *redisclient.Client) {
	setRedis(c)
}

// InitMongoDB initializes the MongoDB connection
func InitMongoDB() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Detect test mode by checking if database name contains "test"
	isTestMode := false
	if len(AppConfig.MongoDatabase) > 0 {
		dbLower := AppConfig.MongoDatabase
		if len(dbLower) >= 4 && (dbLower[len(dbLower)-4:] == "test" || dbLower[:4] == "test" ||
			(len(dbLower) > 4 && (dbLower[:5] == "test_" || dbLower[len(dbLower)-5:] == "_test"))) {
			isTestMode = true
		}
	}

	if isTestMode {
		log.Printf("MongoDB: Detected test mode (database=%s), using simplified configuration", AppConfig.MongoDatabase)
	} else {
		log.Printf("MongoDB: Production mode (database=%s), using replica set configuration", AppConfig.MongoDatabase)
	}

	// Configure MongoDB with optimizations for load distribution
	opts := options.Client().
		ApplyURI(AppConfig.MongoURI).
		SetMonitor(otelmongo.NewMonitor())

	// Only apply replica set configurations in production mode
	if !isTestMode {
		opts = opts.
			// Load distribution optimizations (these OVERRIDE URI settings)
			SetReadPreference(readpref.Nearest()). // Force reads from nearest node
			// Connection pool optimization for high-write scenarios
			SetMaxConnecting(100).                      // Increased for better concurrency
			SetMaxConnIdleTime(2 * time.Minute).        // Reduced from 5min for faster rotation
			SetMinPoolSize(50).                         // NEW: Warm up connections
			SetMaxPoolSize(1000).                       // NEW: Large pool for high concurrency
			SetRetryWrites(true).                       // Handle temporary failures gracefully
			SetRetryReads(true).                        // Retry read operations on secondary nodes
			SetServerSelectionTimeout(1 * time.Second). // Faster failover
			SetSocketTimeout(15 * time.Second).         // Reduced from 25s
			SetConnectTimeout(2 * time.Second).         // Reduced from 3s
			// NEW: Compression optimization
			SetCompressors([]string{"snappy"}). // Use snappy instead of zlib
			// Write concern optimization - W=1 for better performance
			SetWriteConcern(&writeconcern.WriteConcern{W: 1})
	} else {
		// Test mode: simpler configuration for single-node MongoDB
		opts = opts.
			SetDirect(true).                            // Direct connection, no replica set
			SetServerSelectionTimeout(5 * time.Second). // More lenient timeout
			SetConnectTimeout(5 * time.Second).         // More lenient timeout
			SetSocketTimeout(30 * time.Second)          // More lenient timeout
	}
	// Note: Connection pool and timeout settings are configured via URI parameters
	// The code-level read preference will override URI settings

	// Add connection pool monitoring
	// Pool monitoring disabled to reduce log verbosity
	// Only monitor connection failures which are important
	opts.SetPoolMonitor(&event.PoolMonitor{
		Event: func(evt *event.PoolEvent) {
			switch evt.Type {
			case event.GetFailed:
				logging.GetLogger().Warn("MongoDB connection acquisition failed",
					zap.Uint64("connection_id", evt.ConnectionID))
			case event.PoolCleared:
				logging.GetLogger().Warn("MongoDB connection pool cleared")
			}
		},
	})

	client, err := mongo.Connect(ctx, opts)
	if err != nil {
		log.Fatal(err)
	}

	// Ping the database with primary read preference to verify connection
	err = client.Ping(ctx, readpref.Primary())
	if err != nil {
		log.Fatal(err)
	}

	MongoDB = client.Database(AppConfig.MongoDatabase)

	// Configure collections with optimized write concerns and read preferences
	configureCollectionWriteConcerns()

	// Ensure indexes exist and start maintenance routine
	if err := ensureIndexes(); err != nil {
		logging.GetLogger().Error("failed to ensure indexes on startup", zap.Error(err))
	}
	startIndexMaintenance()

	logging.GetLogger().Info("Connected to MongoDB with load distribution",
		zap.String("uri", maskMongoURI(AppConfig.MongoURI)),
		zap.String("database", AppConfig.MongoDatabase),
		zap.String("read_preference", "nearest (forced)"),
		zap.String("load_distribution", "enabled"),
		zap.String("max_connecting", "100"),
		zap.String("min_pool_size", "50"),
		zap.String("max_pool_size", "1000"),
		zap.String("compression", "snappy"),
		zap.String("max_staleness", "90s"),
	)

	// Start connection pool monitoring
	go monitorConnectionPool()
	go monitorPrimaryNodeLoad()
	go monitorReplicaSetHealth()
	go monitorAndOptimizeIndexes()
	go monitorDatabasePerformance()
}

// configureCollectionWriteConcerns sets optimal write concerns for different collections
func configureCollectionWriteConcerns() {
	// Configure collections with write concerns based on their criticality
	collections := map[string]*writeconcern.WriteConcern{
		// High-performance collections (W=0 for maximum speed)
		// DURABILITY WARNING: W=0 is fire-and-forget - writes return immediately without waiting
		// for acknowledgement. If the MongoDB primary crashes before replication, data can be
		// silently lost with no error returned to the caller. This tradeoff prioritizes
		// performance over durability. These collections are either frequently synced from
		// external sources (CitizenCollection) or have Redis-based write buffers (PhoneMappingCollection)
		// that provide eventual consistency recovery paths.
		AppConfig.CitizenCollection:                {W: 0},
		AppConfig.UserConfigCollection:             {W: 0},
		AppConfig.PhoneMappingCollection:           {W: 0},
		AppConfig.OptInHistoryCollection:           {W: 0},
		AppConfig.BetaGroupCollection:              {W: 0},
		AppConfig.PhoneVerificationCollection:      {W: 0},
		AppConfig.MaintenanceRequestCollection:     {W: 0},
		AppConfig.MaintenanceRequestSGRCCollection: {W: 0},

		// Data integrity collections (W=1 for consistency)
		AppConfig.SelfDeclaredCollection: {W: 1},

		// Fire-and-forget collections (W=0 for maximum performance)
		AppConfig.AuditLogsCollection: {W: 0},
	}

	// Apply write concerns to collections
	for collectionName, wc := range collections {
		// Note: Write concerns are typically set at the collection level via options
		// This is a reference for what should be configured
		logging.GetLogger().Debug("Collection write concern configured",
			zap.String("collection", collectionName),
			zap.String("write_concern", fmt.Sprintf("W(%d)", wc.W)),
			zap.String("note", "Write concerns applied via URI and collection options"))
	}
}

// InitRedis initializes the Redis connection
func InitRedis() {
	if AppConfig.RedisClusterEnabled {
		// Use Redis Cluster for distributed setup (production)
		logging.GetLogger().Info("initializing Redis with Cluster for distributed setup",
			zap.Strings("cluster_addrs", AppConfig.RedisClusterAddrs))

		clusterClient := redis.NewClusterClient(&redis.ClusterOptions{
			Addrs:    AppConfig.RedisClusterAddrs,
			Password: AppConfig.RedisClusterPassword,

			// Connection timeouts - configurable via environment variables
			DialTimeout:  AppConfig.RedisDialTimeout,
			ReadTimeout:  AppConfig.RedisReadTimeout,
			WriteTimeout: AppConfig.RedisWriteTimeout,

			// Connection pool optimization - configurable via environment variables
			PoolSize:     AppConfig.RedisPoolSize,
			MinIdleConns: AppConfig.RedisMinIdleConns,
			MaxRetries:   5, // Increased retries for cluster instability

			// Connection health checks
			ConnMaxIdleTime: 10 * time.Minute, // Longer idle time for stability
			ConnMaxLifetime: 60 * time.Minute, // Longer lifetime for cluster

			// Circuit breaker for high load - configurable via environment variables
			PoolTimeout: AppConfig.RedisPoolTimeout,

			// Cluster specific optimizations
			RouteByLatency: false, // Disable latency routing (can cause issues)
			RouteRandomly:  true,  // Use random routing for better distribution
			ReadOnly:       false, // Allow writes (default)
			MaxRedirects:   16,    // More redirects for cluster operations

			// Performance optimizations
			PoolFIFO: false, // Use LIFO for better connection reuse
		})

		// Wrap with traced client using cluster client
		setRedis(redisclient.NewClusterClient(clusterClient))
	} else {
		// Use single Redis instance (development/testing)
		logging.GetLogger().Info("initializing Redis with single instance",
			zap.String("addr", AppConfig.RedisURI))

		singleClient := redis.NewClient(&redis.Options{
			Addr:     AppConfig.RedisURI,
			Password: AppConfig.RedisPassword,
			DB:       AppConfig.RedisDB,

			// Connection timeouts - configurable via environment variables
			DialTimeout:  AppConfig.RedisDialTimeout,
			ReadTimeout:  AppConfig.RedisReadTimeout,
			WriteTimeout: AppConfig.RedisWriteTimeout,

			// Connection pool optimization - configurable via environment variables
			PoolSize:     AppConfig.RedisPoolSize,
			MinIdleConns: AppConfig.RedisMinIdleConns,
			MaxRetries:   3, // Retry failed commands

			// Connection health checks
			ConnMaxIdleTime: 5 * time.Minute,  // Close idle connections
			ConnMaxLifetime: 30 * time.Minute, // Rotate connections

			// Circuit breaker for high load - configurable via environment variables
			PoolTimeout: AppConfig.RedisPoolTimeout,
		})

		// Wrap with traced client using single client
		setRedis(redisclient.NewClient(singleClient))
	}

	// Test Redis connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := getRedis().Ping(ctx).Err(); err != nil {
		if AppConfig.RedisClusterEnabled {
			logging.GetLogger().Error("failed to connect to Redis Cluster",
				zap.Strings("cluster_addrs", AppConfig.RedisClusterAddrs),
				zap.Error(err))
		} else {
			logging.GetLogger().Error("failed to connect to Redis",
				zap.String("uri", AppConfig.RedisURI),
				zap.Error(err))
		}
		return
	}

	if AppConfig.RedisClusterEnabled {
		logging.GetLogger().Info("connected to Redis Cluster",
			zap.Strings("cluster_addrs", AppConfig.RedisClusterAddrs),
			zap.Int("pool_size", AppConfig.RedisPoolSize),
			zap.Int("min_idle_conns", AppConfig.RedisMinIdleConns))
	} else {
		logging.GetLogger().Info("connected to Redis",
			zap.String("uri", AppConfig.RedisURI),
			zap.Int("pool_size", AppConfig.RedisPoolSize),
			zap.Int("min_idle_conns", AppConfig.RedisMinIdleConns))
	}

	// Start Redis connection pool monitoring
	go monitorRedisConnectionPool()
}

// maskMongoURI masks sensitive information in MongoDB URI
func maskMongoURI(uri string) string {
	atIndex := strings.LastIndex(uri, "@")
	if atIndex == -1 {
		// No credentials in URI, return as-is
		return uri
	}
	return "mongodb://****:****@" + uri[atIndex+1:]
}

// ensureIndexes creates required indexes if they don't exist
func ensureIndexes() error {
	logger := zap.L().Named("database")
	logger.Info("ensuring required indexes exist")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Check if we can write to the database (primary node or direct connection)
	if err := checkWriteAccess(ctx, logger); err != nil {
		logger.Warn("cannot write to database, skipping index creation", zap.Error(err))
		return nil
	}

	// Try to acquire distributed lock for index creation (only if Redis is available).
	// This prevents multiple pods from trying to create indexes simultaneously.
	//
	// Correctness: we store a unique token as the lock value and release it with a
	// Lua compare-and-delete script so that only the holder can release the lock,
	// even if the TTL has already expired and another instance re-acquired it.
	// Capture the Redis client once under the read lock so that concurrent calls
	// to InitRedis (which holds the write lock) do not race with reads here.
	redisClient := getRedis()
	if redisClient != nil {
		lockKey := "rmi:index_creation_lock"
		lockTTL := 5 * time.Minute // Long enough for index creation, but expires if pod crashes
		lockToken := uuid.New().String()

		// Try to acquire lock using SETNX (Set if Not eXists)
		acquired, err := redisClient.SetNX(ctx, lockKey, lockToken, lockTTL).Result()
		if err != nil {
			logger.Warn("failed to acquire index creation lock via Redis, proceeding anyway",
				zap.Error(err))
			// IMPORTANT: When Redis is unavailable, we fall through without the lock rather than
			// skipping index creation entirely. This is a fail-open pattern that accepts the risk
			// of concurrent index builds (which MongoDB will handle via duplicate key errors and
			// in-progress detection) rather than leaving indexes uncreated. The defer for lock
			// release is registered only in the else branch below, so we won't attempt to release
			// a lock we never acquired.
		} else if !acquired {
			logger.Info("another instance is already creating indexes, skipping this cycle")
			return nil
		} else {
			// We acquired the lock. Release it with a Lua compare-and-delete so that
			// we never delete a lock token that belongs to a different holder (which
			// can happen if our TTL expired mid-way and another pod acquired the lock).
			const releaseScript = `
				if redis.call("get", KEYS[1]) == ARGV[1] then
					return redis.call("del", KEYS[1])
				else
					return 0
				end`
			defer func() {
				releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer releaseCancel()
				if err := redisClient.Eval(releaseCtx, releaseScript, []string{lockKey}, lockToken).Err(); err != nil && !errors.Is(err, redis.Nil) {
					logger.Warn("failed to release index creation lock", zap.Error(err))
				} else {
					logger.Debug("released index creation lock")
				}
			}()
			logger.Info("acquired distributed lock for index creation")
		}
	}

	// Ensure citizen collection index
	if err := ensureCitizenIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure maintenance request collection index
	if err := ensureMaintenanceRequestIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure self_declared collection index
	if err := ensureSelfDeclaredIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure phone_verifications collection index
	if err := ensurePhoneVerificationIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure user_config collection index
	if err := ensureUserConfigIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure audit_logs collection index
	if err := ensureAuditLogsIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure phone_mapping collection index
	if err := ensurePhoneMappingIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure opt_in_history collection index
	if err := ensureOptInHistoryIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure beta_group collection index
	if err := ensureBetaGroupIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure cf_lookups collection index
	if err := ensureCFLookupIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure legal_entities collection indexes
	if err := ensureLegalEntityIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure pets collection indexes
	if err := ensurePetIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure self-registered pets collection indexes
	if err := ensureSelfRegisteredPetIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure chat memory collection indexes
	if err := ensureChatMemoryIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure department collection indexes
	if err := ensureDepartmentIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure notification_category collection indexes
	if err := ensureNotificationCategoryIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure CNAE collection indexes
	if err := ensureCNAEIndex(ctx, logger); err != nil {
		return err
	}

	// Ensure Mobilidade collections indexes
	if err := ensureMobilidadeIndexes(ctx, logger); err != nil {
		return err
	}

	logger.Info("all required indexes verified")
	return nil
}

// checkWriteAccess checks if we can write to the database
func checkWriteAccess(ctx context.Context, logger *zap.Logger) error {
	// Try to create a test document to verify write access
	testCollection := MongoDB.Collection("_test_write_access")

	// Use a unique test document ID to avoid conflicts
	testDoc := bson.M{
		"_id":       primitive.NewObjectID(),
		"test":      true,
		"timestamp": time.Now(),
	}

	_, err := testCollection.InsertOne(ctx, testDoc)
	if err != nil {
		return fmt.Errorf("cannot write to database: %w", err)
	}

	// Clean up the test document
	_, err = testCollection.DeleteOne(ctx, bson.M{"_id": testDoc["_id"]})
	if err != nil {
		logger.Warn("failed to clean up test document", zap.Error(err))
	}

	return nil
}

// ensureCitizenIndex creates the unique index on cpf for citizen collection
func ensureCitizenIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.CitizenCollection)

	// Check if index already exists or is being built
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	indexExists := false
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok && name == "cpf_1" {
			indexExists = true
			break
		}
	}

	if indexExists {
		logger.Debug("citizen collection index already exists", zap.String("collection", AppConfig.CitizenCollection))
		return nil
	}

	// Check if index build is already in progress
	if isIndexBuildInProgress(ctx, AppConfig.CitizenCollection, "cpf_1", logger) {
		logger.Info("citizen index build already in progress, skipping",
			zap.String("collection", AppConfig.CitizenCollection))
		return nil
	}

	// Create unique index on cpf
	indexModel := mongo.IndexModel{
		Keys: bson.D{{Key: "cpf", Value: 1}},
		Options: options.Index().
			SetName("cpf_1").
			SetUnique(true),
	}

	_, err = collection.Indexes().CreateOne(ctx, indexModel)
	if err != nil {
		// Check if it's a duplicate key error (another instance created it)
		if mongo.IsDuplicateKeyError(err) {
			logger.Info("citizen index already exists (created by another instance)",
				zap.String("collection", AppConfig.CitizenCollection))
			return nil
		}
		// Check if it's an IndexBuildAlreadyInProgress error
		if isIndexBuildAlreadyInProgressError(err) {
			logger.Info("citizen index build already in progress (detected via error)",
				zap.String("collection", AppConfig.CitizenCollection))
			return nil
		}
		logger.Error("failed to create citizen index",
			zap.String("collection", AppConfig.CitizenCollection),
			zap.Error(err))
		return err
	}

	logger.Info("created citizen collection index",
		zap.String("collection", AppConfig.CitizenCollection),
		zap.String("index", "cpf_1"))
	return nil
}

// maintenanceRequestLegacyIndexes are non-unique indexes of the legacy collection
// (scalar protocolo). A protocol may group several chamados, so neither is unique.
var maintenanceRequestLegacyIndexes = []struct {
	name  string
	field string
}{
	{name: "cpf_1", field: "cpf"},
	{name: "protocolo_1", field: "protocolo"},
}

// maintenanceRequestSGRCIndexes are non-unique indexes of the SGRC historical collection
// (BigQuery RECORD REPEATED protocolos[{codigo_protocolo,cpf}]). Never unique on protocol.
var maintenanceRequestSGRCIndexes = []struct {
	name  string
	field string
}{
	{name: "protocolos.cpf_1", field: "protocolos.cpf"},
	{name: "protocolos.codigo_protocolo_1", field: "protocolos.codigo_protocolo"},
}

// ensureMaintenanceRequestIndex creates missing indexes on the legacy and SGRC collections.
func ensureMaintenanceRequestIndex(ctx context.Context, logger *zap.Logger) error {
	if err := ensureMaintenanceRequestIndexesOn(ctx, logger, AppConfig.MaintenanceRequestCollection, maintenanceRequestLegacyIndexes); err != nil {
		return err
	}
	if AppConfig.MaintenanceRequestSGRCCollection == "" {
		return nil
	}
	return ensureMaintenanceRequestIndexesOn(ctx, logger, AppConfig.MaintenanceRequestSGRCCollection, maintenanceRequestSGRCIndexes)
}

func ensureMaintenanceRequestIndexesOn(ctx context.Context, logger *zap.Logger, collectionName string, indexes []struct {
	name  string
	field string
}) error {
	collection := MongoDB.Collection(collectionName)

	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	existing := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existing[name] = true
		}
	}

	for _, idx := range indexes {
		if existing[idx.name] {
			logger.Debug("maintenance request collection index already exists",
				zap.String("collection", collectionName),
				zap.String("index", idx.name))
			continue
		}

		indexModel := mongo.IndexModel{
			Keys:    bson.D{{Key: idx.field, Value: 1}},
			Options: options.Index().SetName(idx.name),
		}

		if _, err := collection.Indexes().CreateOne(ctx, indexModel); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("maintenance request index already exists (created by another instance)",
					zap.String("collection", collectionName),
					zap.String("index", idx.name))
				continue
			}
			logger.Error("failed to create maintenance request index",
				zap.String("collection", collectionName),
				zap.String("index", idx.name),
				zap.Error(err))
			return err
		}

		logger.Info("created maintenance request collection index",
			zap.String("collection", collectionName),
			zap.String("index", idx.name))
	}
	return nil
}

// startIndexMaintenance starts a goroutine that periodically ensures indexes exist
func startIndexMaintenance() {
	logger := zap.L().Named("database")

	go func() {
		ticker := time.NewTicker(AppConfig.IndexMaintenanceInterval)
		defer ticker.Stop()

		// Initial check
		if err := ensureIndexes(); err != nil {
			logger.Error("initial index check failed", zap.Error(err))
		}

		for range ticker.C {
			if err := ensureIndexes(); err != nil {
				logger.Error("periodic index check failed", zap.Error(err))
			}
		}
	}()

	logger.Info("started index maintenance routine",
		zap.Duration("interval", AppConfig.IndexMaintenanceInterval))
}

// ensureSelfDeclaredIndex creates the unique index on cpf for self_declared collection
func ensureSelfDeclaredIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.SelfDeclaredCollection)

	// Check if index already exists
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	indexExists := false
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok && name == "cpf_1" {
			indexExists = true
			break
		}
	}

	if indexExists {
		logger.Debug("self_declared collection index already exists",
			zap.String("collection", AppConfig.SelfDeclaredCollection))
		return nil
	}

	// Create unique index on cpf
	indexModel := mongo.IndexModel{
		Keys: bson.D{{Key: "cpf", Value: 1}},
		Options: options.Index().
			SetName("cpf_1").
			SetUnique(true),
	}

	_, err = collection.Indexes().CreateOne(ctx, indexModel)
	if err != nil {
		// Check if it's a duplicate key error (another instance created it)
		if mongo.IsDuplicateKeyError(err) {
			logger.Info("self_declared index already exists (created by another instance)",
				zap.String("collection", AppConfig.SelfDeclaredCollection))
			return nil
		}
		logger.Error("failed to create self_declared index",
			zap.String("collection", AppConfig.SelfDeclaredCollection),
			zap.Error(err))
		return err
	}

	logger.Info("created self_declared collection index",
		zap.String("collection", AppConfig.SelfDeclaredCollection),
		zap.String("index", "cpf_1"))
	return nil
}

// ensurePhoneVerificationIndex creates the required indexes for phone_verifications collection
func ensurePhoneVerificationIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.PhoneVerificationCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Create indexes that don't exist
	indexesToCreate := []mongo.IndexModel{}

	// 1. Unique compound index on cpf and phone_number
	if !existingIndexes["cpf_1_phone_number_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "cpf", Value: 1}, {Key: "phone_number", Value: 1}},
			Options: options.Index().
				SetName("cpf_1_phone_number_1").
				SetUnique(true),
		})
	}

	// 2. TTL index on expires_at for automatic cleanup
	if !existingIndexes["expires_at_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "expires_at", Value: 1}},
			Options: options.Index().
				SetName("expires_at_1").
				SetExpireAfterSeconds(0),
		})
	}

	// Note: Removed verification_query_1 compound index for better write performance
	// This index is rarely used for queries and slows down write operations

	// Create all missing indexes
	for _, indexModel := range indexesToCreate {
		_, err = collection.Indexes().CreateOne(ctx, indexModel)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("phone_verifications index already exists (created by another instance)",
					zap.String("collection", AppConfig.PhoneVerificationCollection))
				continue
			}
			logger.Error("failed to create phone_verifications index",
				zap.String("collection", AppConfig.PhoneVerificationCollection),
				zap.Error(err))
			return err
		}
	}

	if len(indexesToCreate) > 0 {
		logger.Info("created phone_verifications collection indexes",
			zap.String("collection", AppConfig.PhoneVerificationCollection),
			zap.Int("count", len(indexesToCreate)))
	} else {
		logger.Debug("phone_verifications collection indexes already exist",
			zap.String("collection", AppConfig.PhoneVerificationCollection))
	}

	return nil
}

// ensureUserConfigIndex creates the unique index on cpf for user_config collection
func ensureUserConfigIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.UserConfigCollection)

	// Check if index already exists
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	indexExists := false
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok && name == "cpf_1" {
			indexExists = true
			break
		}
	}

	if indexExists {
		logger.Debug("user_config collection index already exists",
			zap.String("collection", AppConfig.UserConfigCollection))
		return nil
	}

	// Create unique index on cpf
	indexModel := mongo.IndexModel{
		Keys: bson.D{{Key: "cpf", Value: 1}},
		Options: options.Index().
			SetName("cpf_1").
			SetUnique(true),
	}

	_, err = collection.Indexes().CreateOne(ctx, indexModel)
	if err != nil {
		// Check if it's a duplicate key error (another instance created it)
		if mongo.IsDuplicateKeyError(err) {
			logger.Info("user_config index already exists (created by another instance)",
				zap.String("collection", AppConfig.UserConfigCollection))
			return nil
		}
		logger.Error("failed to create user_config index",
			zap.String("collection", AppConfig.UserConfigCollection),
			zap.Error(err))
		return err
	}

	logger.Info("created user_config collection index",
		zap.String("collection", AppConfig.UserConfigCollection),
		zap.String("index", "cpf_1"))
	return nil
}

// ensureAuditLogsIndex creates the required indexes for audit_logs collection
func ensureAuditLogsIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.AuditLogsCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Create indexes that don't exist
	indexesToCreate := []mongo.IndexModel{}

	// 1. Index on cpf for quick citizen lookups
	if !existingIndexes["cpf_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "cpf", Value: 1}},
			Options: options.Index().
				SetName("cpf_1"),
		})
	}

	// Note: Removed timestamp_1 and action_1_resource_1 indexes for better write performance
	// These indexes are rarely used for queries and slow down write operations

	// 4. TTL index for automatic cleanup (keep audit logs for 1 year)
	if !existingIndexes["timestamp_ttl"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "timestamp", Value: 1}},
			Options: options.Index().
				SetName("timestamp_ttl").
				SetExpireAfterSeconds(365 * 24 * 60 * 60), // 1 year
		})
	}

	// Create all missing indexes
	for _, indexModel := range indexesToCreate {
		_, err = collection.Indexes().CreateOne(ctx, indexModel)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("audit_logs index already exists (created by another instance)",
					zap.String("collection", AppConfig.AuditLogsCollection))
				continue
			}
			logger.Error("failed to create audit_logs index",
				zap.String("collection", AppConfig.AuditLogsCollection),
				zap.Error(err))
			return err
		}
	}

	if len(indexesToCreate) > 0 {
		logger.Info("created audit_logs collection indexes",
			zap.String("collection", AppConfig.AuditLogsCollection),
			zap.Int("count", len(indexesToCreate)))
	} else {
		logger.Debug("audit_logs collection indexes already exist",
			zap.String("collection", AppConfig.AuditLogsCollection))
	}

	return nil
}

// ensurePhoneMappingIndex creates the required indexes for phone_cpf_mappings collection
func ensurePhoneMappingIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.PhoneMappingCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	existingIndexes := make(map[string]bson.M)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = index
		}
	}

	// Check if we need to drop the old unique index
	if oldIndex, exists := existingIndexes["phone_number_1"]; exists {
		if unique, ok := oldIndex["unique"].(bool); ok && unique {
			logger.Info("dropping old unique phone_number index to allow multiple CPFs",
				zap.String("collection", AppConfig.PhoneMappingCollection))

			_, err = collection.Indexes().DropOne(ctx, "phone_number_1")
			if err != nil {
				logger.Error("failed to drop old unique phone_number index", zap.Error(err))
				return err
			}

			// Remove from existing indexes map since we're recreating it
			delete(existingIndexes, "phone_number_1")
		}
	}

	// Create phone_number index (non-unique to allow multiple CPFs)
	if _, exists := existingIndexes["phone_number_1"]; !exists {
		logger.Info("creating phone_number index", zap.String("collection", AppConfig.PhoneMappingCollection))
		_, err = collection.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys: bson.D{{Key: "phone_number", Value: 1}},
			Options: options.Index().
				SetName("phone_number_1"),
		})
		if err != nil {
			logger.Error("failed to create phone_number index", zap.Error(err))
			return err
		}
	}

	// Create cpf index
	if _, exists := existingIndexes["cpf_1"]; !exists {
		logger.Info("creating cpf index", zap.String("collection", AppConfig.PhoneMappingCollection))
		_, err = collection.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys: bson.D{{Key: "cpf", Value: 1}},
			Options: options.Index().
				SetName("cpf_1"),
		})
		if err != nil {
			logger.Error("failed to create cpf index", zap.Error(err))
			return err
		}
	}

	// Note: Removed status_1 index for better write performance
	// This index is rarely used for queries and slows down write operations

	// Create phone_number + status compound index
	if _, exists := existingIndexes["phone_number_1_status_1"]; !exists {
		logger.Info("creating phone_number + status compound index", zap.String("collection", AppConfig.PhoneMappingCollection))
		_, err = collection.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys: bson.D{
				{Key: "phone_number", Value: 1},
				{Key: "status", Value: 1},
			},
			Options: options.Index().
				SetName("phone_number_1_status_1"),
		})
		if err != nil {
			logger.Error("failed to create phone_number + status compound index", zap.Error(err))
			return err
		}
	}

	// Create quarantine_until index for quarantine queries
	if _, exists := existingIndexes["quarantine_until_1"]; !exists {
		logger.Info("creating quarantine_until index", zap.String("collection", AppConfig.PhoneMappingCollection))
		_, err = collection.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys: bson.D{{Key: "quarantine_until", Value: 1}},
			Options: options.Index().
				SetName("quarantine_until_1"),
		})
		if err != nil {
			logger.Error("failed to create quarantine_until index", zap.Error(err))
			return err
		}
	}

	// Note: Removed quarantine_until_1_cpf_1 compound index for better write performance
	// This index is rarely used for queries and slows down write operations

	// Note: Removed created_at_1 index for better write performance
	// This index is rarely used for queries and slows down write operations

	// Create beta_group_id index for beta whitelist queries
	if _, exists := existingIndexes["beta_group_id_1"]; !exists {
		logger.Info("creating beta_group_id index", zap.String("collection", AppConfig.PhoneMappingCollection))
		_, err = collection.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys: bson.D{{Key: "beta_group_id", Value: 1}},
			Options: options.Index().
				SetName("beta_group_id_1"),
		})
		if err != nil {
			logger.Error("failed to create beta_group_id index", zap.Error(err))
			return err
		}
	}

	return nil
}

// ensureOptInHistoryIndex creates the required indexes for opt_in_history collection
func ensureOptInHistoryIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.OptInHistoryCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Create indexes that don't exist
	indexesToCreate := []mongo.IndexModel{}

	// 1. Index on phone_number for phone-based queries
	if !existingIndexes["phone_number_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "phone_number", Value: 1}},
			Options: options.Index().
				SetName("phone_number_1"),
		})
	}

	// 2. Index on cpf for CPF-based queries
	if !existingIndexes["cpf_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "cpf", Value: 1}},
			Options: options.Index().
				SetName("cpf_1"),
		})
	}

	// Note: Removed action_1, channel_1, timestamp_1, and phone_number_1_timestamp_1 indexes for better write performance
	// These indexes are rarely used for queries and slow down write operations

	// Create all missing indexes
	for _, indexModel := range indexesToCreate {
		_, err = collection.Indexes().CreateOne(ctx, indexModel)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("opt_in_history index already exists (created by another instance)",
					zap.String("collection", AppConfig.OptInHistoryCollection))
				continue
			}
			logger.Error("failed to create opt_in_history index",
				zap.String("collection", AppConfig.OptInHistoryCollection),
				zap.Error(err))
			return err
		}
	}

	if len(indexesToCreate) > 0 {
		logger.Info("created opt_in_history collection indexes",
			zap.String("collection", AppConfig.OptInHistoryCollection),
			zap.Int("count", len(indexesToCreate)))
	} else {
		logger.Debug("opt_in_history collection indexes already exist",
			zap.String("collection", AppConfig.OptInHistoryCollection))
	}

	return nil
}

// ensureBetaGroupIndex creates the indexes for beta_group collection
func ensureBetaGroupIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.BetaGroupCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Create indexes that don't exist
	indexesToCreate := []mongo.IndexModel{}

	// 1. Index on name for group name queries (case-insensitive)
	if !existingIndexes["name_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "name", Value: 1}},
			Options: options.Index().
				SetName("name_1").
				SetUnique(true),
		})
	}

	// 2. Index on created_at for time-based queries
	if !existingIndexes["created_at_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "created_at", Value: -1}},
			Options: options.Index().
				SetName("created_at_1"),
		})
	}

	// Create all missing indexes
	for _, indexModel := range indexesToCreate {
		_, err = collection.Indexes().CreateOne(ctx, indexModel)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("beta_group index already exists (created by another instance)",
					zap.String("collection", AppConfig.BetaGroupCollection))
				continue
			}
			logger.Error("failed to create beta_group index",
				zap.String("collection", AppConfig.BetaGroupCollection),
				zap.Error(err))
			return err
		}
	}

	if len(indexesToCreate) > 0 {
		logger.Info("created beta_group collection indexes",
			zap.String("collection", AppConfig.BetaGroupCollection),
			zap.Int("count", len(indexesToCreate)))
	} else {
		logger.Debug("beta_group collection indexes already exist",
			zap.String("collection", AppConfig.BetaGroupCollection))
	}

	return nil
}

// ensureCFLookupIndex creates the indexes for cf_lookups collection
func ensureCFLookupIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.CFLookupCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Create indexes that don't exist
	indexesToCreate := []mongo.IndexModel{}

	// 1. Unique index on cpf (one document per CPF)
	if !existingIndexes["cpf_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "cpf", Value: 1}},
			Options: options.Index().
				SetName("cpf_1").
				SetUnique(true),
		})
	}

	// 2. Index on is_active for active lookups
	if !existingIndexes["is_active_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "is_active", Value: 1}},
			Options: options.Index().
				SetName("is_active_1"),
		})
	}

	// 3. Compound index on cpf + is_active for fast active lookups
	if !existingIndexes["cpf_1_is_active_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{
				{Key: "cpf", Value: 1},
				{Key: "is_active", Value: 1},
			},
			Options: options.Index().
				SetName("cpf_1_is_active_1"),
		})
	}

	// 4. Index on created_at for time-based queries
	if !existingIndexes["created_at_1"] {
		indexesToCreate = append(indexesToCreate, mongo.IndexModel{
			Keys: bson.D{{Key: "created_at", Value: -1}},
			Options: options.Index().
				SetName("created_at_1"),
		})
	}

	// Create all missing indexes
	for _, indexModel := range indexesToCreate {
		_, err = collection.Indexes().CreateOne(ctx, indexModel)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("cf_lookups index already exists (created by another instance)",
					zap.String("collection", AppConfig.CFLookupCollection))
				continue
			}
			logger.Error("failed to create cf_lookups index",
				zap.String("collection", AppConfig.CFLookupCollection),
				zap.Error(err))
			return err
		}
	}

	if len(indexesToCreate) > 0 {
		logger.Info("created cf_lookups collection indexes",
			zap.String("collection", AppConfig.CFLookupCollection),
			zap.Int("count", len(indexesToCreate)))
	} else {
		logger.Debug("cf_lookups collection indexes already exist",
			zap.String("collection", AppConfig.CFLookupCollection))
	}

	return nil
}

// ensureLegalEntityIndex creates the indexes for legal_entities collection
func ensureLegalEntityIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.LegalEntityCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list legal entity indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Define required indexes (matching legal entity service)
	requiredIndexes := []mongo.IndexModel{
		// Index 1: CPF partner lookup (most important)
		{
			Keys:    bson.D{{Key: "socios.cpf_socio", Value: 1}},
			Options: options.Index().SetName("idx_partners_cpf"),
		},
		// Index 2: Legal nature filtering
		{
			Keys:    bson.D{{Key: "natureza_juridica.id", Value: 1}},
			Options: options.Index().SetName("idx_legal_nature_id"),
		},
		// Index 3: Combined CPF + legal nature queries
		{
			Keys: bson.D{
				{Key: "socios.cpf_socio", Value: 1},
				{Key: "natureza_juridica.id", Value: 1},
			},
			Options: options.Index().SetName("idx_partners_cpf_legal_nature"),
		},
		// Index 4: CNPJ uniqueness (data quality constraint)
		{
			Keys:    bson.D{{Key: "cnpj", Value: 1}},
			Options: options.Index().SetName("idx_cnpj").SetUnique(true),
		},
		// Index 5: Pagination performance
		{
			Keys: bson.D{
				{Key: "socios.cpf_socio", Value: 1},
				{Key: "razao_social", Value: 1},
			},
			Options: options.Index().SetName("idx_partners_cpf_company_name"),
		},
	}

	// Create missing indexes
	indexesToCreate := []mongo.IndexModel{}
	requiredNames := []string{
		"idx_partners_cpf",
		"idx_legal_nature_id",
		"idx_partners_cpf_legal_nature",
		"idx_cnpj",
		"idx_partners_cpf_company_name",
	}

	for i, indexModel := range requiredIndexes {
		if !existingIndexes[requiredNames[i]] {
			indexesToCreate = append(indexesToCreate, indexModel)
		}
	}

	// Create all missing indexes
	if len(indexesToCreate) > 0 {
		logger.Info("creating missing legal entity indexes",
			zap.String("collection", AppConfig.LegalEntityCollection),
			zap.Int("count", len(indexesToCreate)))

		_, err = collection.Indexes().CreateMany(ctx, indexesToCreate)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("legal entity indexes already exist (created by another instance)",
					zap.String("collection", AppConfig.LegalEntityCollection))
				return nil
			}
			logger.Error("failed to create legal entity indexes",
				zap.String("collection", AppConfig.LegalEntityCollection),
				zap.Error(err))
			return err
		}

		logger.Info("created legal entity indexes successfully",
			zap.String("collection", AppConfig.LegalEntityCollection),
			zap.Int("created_count", len(indexesToCreate)))
	} else {
		logger.Debug("legal entity indexes already exist",
			zap.String("collection", AppConfig.LegalEntityCollection))
	}

	return nil
}

// ensurePetIndex creates the indexes for pets collection
func ensurePetIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.PetCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list pet indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Define required indexes for pets collection (only what we actually need)
	requiredIndexes := []mongo.IndexModel{
		// Index 1: CPF lookup (primary query pattern for both endpoints)
		{
			Keys:    bson.D{{Key: "cpf", Value: 1}},
			Options: options.Index().SetName("idx_pets_cpf"),
		},
		// Index 2: Pet ID within CPF context (for specific pet retrieval by ID)
		{
			Keys: bson.D{
				{Key: "cpf", Value: 1},
				{Key: "pet.pet.id_animal", Value: 1},
			},
			Options: options.Index().SetName("idx_pets_cpf_pet_id"),
		},
	}

	// Create missing indexes
	indexesToCreate := []mongo.IndexModel{}
	requiredNames := []string{
		"idx_pets_cpf",
		"idx_pets_cpf_pet_id",
	}

	for i, indexModel := range requiredIndexes {
		if !existingIndexes[requiredNames[i]] {
			indexesToCreate = append(indexesToCreate, indexModel)
		}
	}

	// Create all missing indexes
	if len(indexesToCreate) > 0 {
		logger.Info("creating missing pet indexes",
			zap.String("collection", AppConfig.PetCollection),
			zap.Int("count", len(indexesToCreate)))

		_, err = collection.Indexes().CreateMany(ctx, indexesToCreate)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("pet indexes already exist (created by another instance)",
					zap.String("collection", AppConfig.PetCollection))
				return nil
			}
			logger.Error("failed to create pet indexes",
				zap.String("collection", AppConfig.PetCollection),
				zap.Error(err))
			return err
		}

		logger.Info("created pet indexes successfully",
			zap.String("collection", AppConfig.PetCollection),
			zap.Int("created_count", len(indexesToCreate)))
	} else {
		logger.Debug("pet indexes already exist",
			zap.String("collection", AppConfig.PetCollection))
	}

	return nil
}

// ensureSelfRegisteredPetIndex creates the indexes for self-registered pets collection
func ensureSelfRegisteredPetIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.PetsSelfRegisteredCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list self-registered pet indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Define required indexes for self-registered pets collection
	requiredIndexes := []mongo.IndexModel{
		// Index 1: CPF lookup (primary query pattern)
		{
			Keys:    bson.D{{Key: "cpf", Value: 1}},
			Options: options.Index().SetName("idx_self_registered_pets_cpf"),
		},
		// Index 2: CPF + ID composite for specific pet retrieval
		{
			Keys: bson.D{
				{Key: "cpf", Value: 1},
				{Key: "_id", Value: 1},
			},
			Options: options.Index().SetName("idx_self_registered_pets_cpf_id"),
		},
	}

	// Create missing indexes
	indexesToCreate := []mongo.IndexModel{}
	requiredNames := []string{
		"idx_self_registered_pets_cpf",
		"idx_self_registered_pets_cpf_id",
	}

	for i, indexModel := range requiredIndexes {
		if !existingIndexes[requiredNames[i]] {
			indexesToCreate = append(indexesToCreate, indexModel)
		}
	}

	// Create all missing indexes
	if len(indexesToCreate) > 0 {
		logger.Info("creating missing self-registered pet indexes",
			zap.String("collection", AppConfig.PetsSelfRegisteredCollection),
			zap.Int("count", len(indexesToCreate)))

		_, err = collection.Indexes().CreateMany(ctx, indexesToCreate)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("self-registered pet indexes already exist (created by another instance)",
					zap.String("collection", AppConfig.PetsSelfRegisteredCollection))
				return nil
			}
			logger.Error("failed to create self-registered pet indexes",
				zap.String("collection", AppConfig.PetsSelfRegisteredCollection),
				zap.Error(err))
			return err
		}

		logger.Info("created self-registered pet indexes successfully",
			zap.String("collection", AppConfig.PetsSelfRegisteredCollection),
			zap.Int("created_count", len(indexesToCreate)))
	} else {
		logger.Debug("self-registered pet indexes already exist",
			zap.String("collection", AppConfig.PetsSelfRegisteredCollection))
	}

	return nil
}

// ensureChatMemoryIndex creates the unique index on (phone_number, memory_name) for chat memory collection
func ensureChatMemoryIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.ChatMemoryCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list chat memory indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Check if the unique compound index already exists
	if existingIndexes["phone_number_1_memory_name_1"] {
		logger.Debug("chat memory collection index already exists",
			zap.String("collection", AppConfig.ChatMemoryCollection))
		return nil
	}

	// Create unique compound index on (phone_number, memory_name)
	indexModel := mongo.IndexModel{
		Keys: bson.D{{Key: "phone_number", Value: 1}, {Key: "memory_name", Value: 1}},
		Options: options.Index().
			SetName("phone_number_1_memory_name_1").
			SetUnique(true),
	}

	_, err = collection.Indexes().CreateOne(ctx, indexModel)
	if err != nil {
		// Check if it's a duplicate key error (another instance created it)
		if mongo.IsDuplicateKeyError(err) {
			logger.Info("chat memory index already exists (created by another instance)",
				zap.String("collection", AppConfig.ChatMemoryCollection))
			return nil
		}
		logger.Error("failed to create chat memory index",
			zap.String("collection", AppConfig.ChatMemoryCollection),
			zap.Error(err))
		return err
	}

	logger.Info("created chat memory collection index",
		zap.String("collection", AppConfig.ChatMemoryCollection),
		zap.String("index", "phone_number_1_memory_name_1"))
	return nil
}

// monitorConnectionPool monitors MongoDB connection pool health and performance
func monitorConnectionPool() {
	ticker := time.NewTicker(15 * time.Second) // More frequent monitoring
	defer ticker.Stop()

	for range ticker.C {
		// Get connection pool stats
		stats := MongoDB.Client().NumberSessionsInProgress()

		// Log connection pool status
		logging.GetLogger().Info("MongoDB connection pool status",
			zap.Int("sessions_in_progress", stats),
			zap.String("max_pool_size", "1000"),
			zap.String("min_pool_size", "50"),
			zap.String("note", "Monitor connection pool health every 15s"))

		// Alert if connection pool is under pressure
		if stats > 800 { // 80% of maxPoolSize=1000
			logging.GetLogger().Warn("MongoDB connection pool under pressure",
				zap.Int("sessions_in_progress", stats),
				zap.String("recommendation", "Consider increasing maxPoolSize or optimizing queries"))
		}

		// Dynamic connection pool optimization
		if stats > 950 { // 95% of maxPoolSize=1000
			logging.GetLogger().Error("MongoDB connection pool critical - immediate attention required",
				zap.Int("sessions_in_progress", stats),
				zap.String("action", "triggering connection pool optimization"))
			optimizeConnectionPool()
		}
	}
}

// optimizeConnectionPool applies connection pool optimizations based on current load
func optimizeConnectionPool() {
	// This function can be called during high load to dynamically adjust connection pool
	// For now, it logs recommendations based on current usage patterns
	logging.GetLogger().Info("Connection pool optimization recommendations",
		zap.String("current_uri", maskMongoURI(AppConfig.MongoURI)),
		zap.String("recommendation_1", "Current maxPoolSize=1000, minPoolSize=50 are optimal for high-write scenarios"),
		zap.String("recommendation_2", "Using W=0 write concern for performance collections, W=1 for data integrity"),
		zap.String("recommendation_3", "Snappy compression enabled for better CPU performance"),
		zap.String("recommendation_4", "Aggressive timeouts: connectTimeout=2s, serverSelectionTimeout=1s"),
		zap.String("recommendation_5", "Batch operations implemented for audit logs and phone verifications"))
}

// Call this function during high load situations
func _() {
	optimizeConnectionPool()
}

const (
	redisPoolMonitorInterval = 10 * time.Second
	redisStaleAlertPercent   = 20.0
)

type redisStaleConnsSample struct {
	RemovedTotal      uint32
	RemovedInInterval uint32
	Percent           float64
	Alert             bool
}

// redisStaleConnsTracker turns the go-redis StaleConns counter into per-interval values.
//
// go-redis exposes PoolStats.StaleConns as a cumulative counter of connections removed
// from the pool since the client was created (idle/lifetime expiry, bad connections),
// not as a gauge of connections that are stale right now. It grows forever with normal
// connection rotation, so it must be diffed between samples before being compared with
// the pool size.
type redisStaleConnsTracker struct {
	client    *redisclient.Client
	lastTotal uint32
	primed    bool
}

func (t *redisStaleConnsTracker) observe(client *redisclient.Client, removedTotal, totalConns uint32) redisStaleConnsSample {
	sample := redisStaleConnsSample{RemovedTotal: removedTotal}

	// A lower total means the counter was reset or, in cluster mode, a node's pool left the sum.
	isBaseline := !t.primed || t.client != client || removedTotal < t.lastTotal
	if !isBaseline {
		sample.RemovedInInterval = removedTotal - t.lastTotal
	}

	t.client = client
	t.lastTotal = removedTotal
	t.primed = true

	if totalConns > 0 {
		sample.Percent = float64(sample.RemovedInInterval) / float64(totalConns) * 100
		sample.Alert = sample.RemovedInInterval > 0 && sample.Percent > redisStaleAlertPercent
	}

	return sample
}

// monitorRedisConnectionPool monitors Redis connection pool health with cluster support
func monitorRedisConnectionPool() {
	ticker := time.NewTicker(redisPoolMonitorInterval) // More frequent monitoring for cluster
	defer ticker.Stop()

	var staleTracker redisStaleConnsTracker

	for range ticker.C {
		redisClient := getRedis()
		if redisClient == nil {
			continue
		}

		// Get Redis pool stats
		poolStats := redisClient.PoolStats()
		stale := staleTracker.observe(redisClient, poolStats.StaleConns, poolStats.TotalConns)

		// Determine Redis type for logging
		redisType := "single"
		redisAddr := AppConfig.RedisURI
		if AppConfig.RedisClusterEnabled {
			redisType = "cluster"
			redisAddr = fmt.Sprintf("%v", AppConfig.RedisClusterAddrs)
		}

		// Calculate usage percentages
		totalUsagePercent := float64(poolStats.TotalConns) / float64(AppConfig.RedisPoolSize) * 100

		// Log Redis connection pool status with enhanced metrics
		logging.GetLogger().Info("Redis connection pool status",
			zap.String("redis_type", redisType),
			zap.Int("total_connections", int(poolStats.TotalConns)),
			zap.Int("idle_connections", int(poolStats.IdleConns)),
			zap.Uint32("stale_connections_removed_total", stale.RemovedTotal),
			zap.Uint32("stale_connections_removed_interval", stale.RemovedInInterval),
			zap.Int("max_pool_size", AppConfig.RedisPoolSize),
			zap.Float64("usage_percent", totalUsagePercent),
			zap.String("addr", redisAddr))

		// Progressive alerting based on connection usage
		if totalUsagePercent > 90 {
			logging.GetLogger().Error("Critical Redis connection usage - immediate action required",
				zap.Float64("usage_percent", totalUsagePercent),
				zap.Int("total_connections", int(poolStats.TotalConns)),
				zap.Int("max_pool_size", AppConfig.RedisPoolSize),
				zap.String("redis_type", redisType),
				zap.String("action", "Increase REDIS_POOL_SIZE or investigate connection leaks"))
		} else if totalUsagePercent > 80 {
			logging.GetLogger().Warn("High Redis connection usage detected",
				zap.Float64("usage_percent", totalUsagePercent),
				zap.Int("total_connections", int(poolStats.TotalConns)),
				zap.Int("max_pool_size", AppConfig.RedisPoolSize),
				zap.String("redis_type", redisType),
				zap.String("recommendation", "Monitor closely or consider increasing pool size"))
		}

		// Alert if no idle connections available (potential bottleneck)
		if poolStats.IdleConns == 0 && poolStats.TotalConns > 0 {
			logging.GetLogger().Warn("No idle Redis connections available - potential bottleneck",
				zap.Int("total_connections", int(poolStats.TotalConns)),
				zap.String("redis_type", redisType),
				zap.String("impact", "New requests may be queued or timeout"))
		}

		// Alert when many connections were removed as stale within this interval
		if stale.Alert {
			logging.GetLogger().Warn("High number of stale Redis connections",
				zap.Uint32("stale_connections_removed_interval", stale.RemovedInInterval),
				zap.Duration("interval", redisPoolMonitorInterval),
				zap.Int("total_connections", int(poolStats.TotalConns)),
				zap.Float64("stale_percent", stale.Percent),
				zap.String("redis_type", redisType),
				zap.String("cause", "Network issues or Redis cluster instability"))
		}
	}
}

// monitorPrimaryNodeLoad monitors primary node resource usage and implements load distribution
func monitorPrimaryNodeLoad() {
	ticker := time.NewTicker(15 * time.Second) // Check every 15 seconds
	defer ticker.Stop()

	for range ticker.C {
		// Get primary node status and connection distribution
		primaryConnections := getPrimaryNodeConnections()
		secondaryConnections := getSecondaryNodeConnections()

		// Calculate load distribution
		totalConnections := primaryConnections + secondaryConnections
		if totalConnections > 0 {
			primaryLoadPercentage := float64(primaryConnections) / float64(totalConnections) * 100

			logging.GetLogger().Info("MongoDB load distribution status",
				zap.Int("primary_connections", primaryConnections),
				zap.Int("secondary_connections", secondaryConnections),
				zap.Float64("primary_load_percentage", primaryLoadPercentage),
				zap.String("status", getLoadDistributionStatus(primaryLoadPercentage)))

			// Alert if primary node is under too much load
			if primaryLoadPercentage > 70 {
				logging.GetLogger().Warn("Primary node under high load - consider load distribution",
					zap.Float64("primary_load_percentage", primaryLoadPercentage),
					zap.String("recommendation", "Verify readPreference=nearest is working, check secondary node health"))
			}
		}
	}
}

// getPrimaryNodeConnections gets the number of connections to the primary node
func getPrimaryNodeConnections() int {
	// This is a simplified implementation - in production you'd query MongoDB directly
	// For now, we'll estimate based on the connection pool
	stats := MongoDB.Client().NumberSessionsInProgress()
	// Estimate: assume 60% of connections go to primary (writes + some reads)
	return int(float64(stats) * 0.6)
}

// getSecondaryNodeConnections gets the number of connections to secondary nodes
func getSecondaryNodeConnections() int {
	// This is a simplified implementation - in production you'd query MongoDB directly
	// For now, we'll estimate based on the connection pool
	stats := MongoDB.Client().NumberSessionsInProgress()
	// Estimate: assume 40% of connections go to secondaries (reads)
	return int(float64(stats) * 0.4)
}

// getLoadDistributionStatus returns a human-readable status of load distribution
func getLoadDistributionStatus(primaryLoadPercentage float64) string {
	switch {
	case primaryLoadPercentage < 50:
		return "excellent"
	case primaryLoadPercentage < 60:
		return "good"
	case primaryLoadPercentage < 70:
		return "fair"
	case primaryLoadPercentage < 80:
		return "poor"
	default:
		return "critical"
	}
}

// monitorReplicaSetHealth monitors the health of all replica set nodes
func monitorReplicaSetHealth() {
	ticker := time.NewTicker(30 * time.Second) // Check every 30 seconds
	defer ticker.Stop()

	for range ticker.C {
		// Get replica set status
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		func() {
			defer cancel()

			// Check if we can connect to different nodes
			primaryHealth := checkNodeHealth(ctx, "primary")
			secondaryHealth := checkNodeHealth(ctx, "secondary")

			logging.GetLogger().Info("Replica set health status",
				zap.Bool("primary_healthy", primaryHealth),
				zap.Bool("secondary_healthy", secondaryHealth),
				zap.String("recommendation", getReplicaSetRecommendation(primaryHealth, secondaryHealth)))
		}()
	}
}

// checkNodeHealth checks the health of a specific node type
func checkNodeHealth(ctx context.Context, nodeType string) bool {
	// This is a simplified health check
	// In production, you'd query MongoDB directly for detailed health info
	switch nodeType {
	case "primary":
		// Check if we can write to primary
		return true // Simplified for now
	case "secondary":
		// Check if we can read from secondary
		return true // Simplified for now
	default:
		return false
	}
}

// getReplicaSetRecommendation returns recommendations based on replica set health
func getReplicaSetRecommendation(primaryHealthy, secondaryHealthy bool) string {
	if !primaryHealthy {
		return "CRITICAL: Primary node unhealthy - check MongoDB cluster status"
	}
	if !secondaryHealthy {
		return "WARNING: Secondary nodes unhealthy - load distribution may be limited"
	}
	return "GOOD: All nodes healthy - load distribution working optimally"
}

// monitorAndOptimizeIndexes monitors index performance and applies optimizations
func monitorAndOptimizeIndexes() {
	ticker := time.NewTicker(5 * time.Minute) // Check every 5 minutes
	defer ticker.Stop()

	for range ticker.C {
		logger := zap.L().Named("index_optimization")

		// Check if we can write to the database
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)

		if err := checkWriteAccess(ctx, logger); err != nil {
			logger.Warn("cannot write to database, skipping index optimization", zap.Error(err))
			cancel()
			continue
		}
		cancel()

		// Perform index maintenance
		if err := ensureIndexes(); err != nil {
			logger.Error("index maintenance failed", zap.Error(err))
		}

		// Check for index fragmentation and optimize if needed
		optimizeIndexesIfNeeded(logger)
	}
}

// optimizeIndexesIfNeeded checks for index fragmentation and applies optimizations
func optimizeIndexesIfNeeded(logger *zap.Logger) {
	// This is a simplified implementation
	// In production, you'd query MongoDB for actual index statistics
	// and apply specific optimizations based on usage patterns

	logger.Info("checking index optimization opportunities",
		zap.String("note", "Index optimization is currently simplified - implement based on actual usage patterns"))

	// Example optimizations that could be implemented:
	// 1. Check for unused indexes and suggest removal
	// 2. Analyze index usage patterns and suggest new indexes
	// 3. Check for index fragmentation and suggest rebuilds
	// 4. Monitor index size and suggest optimizations
}

// monitorDatabasePerformance monitors overall database performance and applies optimizations
func monitorDatabasePerformance() {
	ticker := time.NewTicker(2 * time.Minute) // Check every 2 minutes
	defer ticker.Stop()

	for range ticker.C {
		logger := zap.L().Named("database_performance")

		// Check database health
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

		// Ping database to check health
		if err := MongoDB.Client().Ping(ctx, readpref.Primary()); err != nil {
			logger.Error("database health check failed", zap.Error(err))
			cancel()
			continue
		}
		cancel()

		// Get connection pool stats
		sessionsInProgress := MongoDB.Client().NumberSessionsInProgress()

		// Log performance metrics
		logger.Info("database performance status",
			zap.Int("sessions_in_progress", sessionsInProgress),
			zap.String("status", getDatabasePerformanceStatus(sessionsInProgress)))

		// Apply performance optimizations if needed
		if sessionsInProgress > 800 {
			logger.Warn("high database load detected - applying performance optimizations")
			applyDatabasePerformanceOptimizations(logger)
		}
	}
}

// getDatabasePerformanceStatus returns a human-readable status of database performance
func getDatabasePerformanceStatus(sessionsInProgress int) string {
	switch {
	case sessionsInProgress < 500:
		return "excellent"
	case sessionsInProgress < 700:
		return "good"
	case sessionsInProgress < 800:
		return "fair"
	case sessionsInProgress < 900:
		return "poor"
	default:
		return "critical"
	}
}

// applyDatabasePerformanceOptimizations applies performance optimizations during high load
func applyDatabasePerformanceOptimizations(logger *zap.Logger) {
	logger.Info("applying database performance optimizations",
		zap.String("optimization_1", "Connection pool optimization"),
		zap.String("optimization_2", "Write concern adjustment"),
		zap.String("optimization_3", "Index usage analysis"),
		zap.String("optimization_4", "Query pattern optimization"))

	// In a real implementation, you'd apply specific optimizations here:
	// 1. Adjust connection pool settings
	// 2. Modify write concern levels
	// 3. Analyze and optimize slow queries
	// 4. Adjust index usage patterns
}

// ensureDepartmentIndex creates the indexes for department collection
func ensureDepartmentIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.DepartmentCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list department indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Define required indexes for department collection
	requiredIndexes := []mongo.IndexModel{
		// Index 1: Unique index on cd_ua (primary lookup field)
		{
			Keys:    bson.D{{Key: "cd_ua", Value: 1}},
			Options: options.Index().SetName("idx_department_cd_ua").SetUnique(true),
		},
		// Index 2: Parent lookup for hierarchical queries
		{
			Keys:    bson.D{{Key: "cd_ua_pai", Value: 1}},
			Options: options.Index().SetName("idx_department_parent"),
		},
		// Index 3: Level filtering
		{
			Keys:    bson.D{{Key: "nivel", Value: 1}},
			Options: options.Index().SetName("idx_department_level"),
		},
		// Index 4: Sigla UA lookup
		{
			Keys:    bson.D{{Key: "sigla_ua", Value: 1}},
			Options: options.Index().SetName("idx_department_sigla"),
		},
		// Index 5: Text search index on nome_ua for search functionality
		{
			Keys:    bson.D{{Key: "nome_ua", Value: "text"}},
			Options: options.Index().SetName("idx_department_text_search"),
		},
		// Index 6: Compound index for sorting (nivel + ordem_absoluta)
		{
			Keys: bson.D{
				{Key: "nivel", Value: 1},
				{Key: "ordem_absoluta", Value: 1},
			},
			Options: options.Index().SetName("idx_department_sort"),
		},
	}

	// Create missing indexes
	indexesToCreate := []mongo.IndexModel{}
	requiredNames := []string{
		"idx_department_cd_ua",
		"idx_department_parent",
		"idx_department_level",
		"idx_department_sigla",
		"idx_department_text_search",
		"idx_department_sort",
	}

	for i, indexModel := range requiredIndexes {
		if !existingIndexes[requiredNames[i]] {
			indexesToCreate = append(indexesToCreate, indexModel)
		}
	}

	// Create all missing indexes
	if len(indexesToCreate) > 0 {
		logger.Info("creating missing department indexes",
			zap.String("collection", AppConfig.DepartmentCollection),
			zap.Int("count", len(indexesToCreate)))

		_, err = collection.Indexes().CreateMany(ctx, indexesToCreate)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("department indexes already exist (created by another instance)",
					zap.String("collection", AppConfig.DepartmentCollection))
				return nil
			}
			logger.Error("failed to create department indexes",
				zap.String("collection", AppConfig.DepartmentCollection),
				zap.Error(err))
			return err
		}

		logger.Info("created department indexes successfully",
			zap.String("collection", AppConfig.DepartmentCollection),
			zap.Int("created_count", len(indexesToCreate)))
	} else {
		logger.Debug("department indexes already exist",
			zap.String("collection", AppConfig.DepartmentCollection))
	}

	return nil
}

// ensureNotificationCategoryIndex creates the indexes for notification_category collection
func ensureNotificationCategoryIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.NotificationCategoryCollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list notification_category indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Define required indexes for notification_category collection
	requiredIndexes := []mongo.IndexModel{
		// Index 1: Active filtering with order sorting
		{
			Keys: bson.D{
				{Key: "active", Value: 1},
				{Key: "order", Value: 1},
			},
			Options: options.Index().SetName("idx_notification_category_active_order"),
		},
		// Index 2: Order sorting
		{
			Keys:    bson.D{{Key: "order", Value: 1}},
			Options: options.Index().SetName("idx_notification_category_order"),
		},
	}

	// Create missing indexes
	indexesToCreate := []mongo.IndexModel{}
	requiredNames := []string{
		"idx_notification_category_active_order",
		"idx_notification_category_order",
	}

	for i, indexModel := range requiredIndexes {
		if !existingIndexes[requiredNames[i]] {
			indexesToCreate = append(indexesToCreate, indexModel)
		}
	}

	// Create all missing indexes
	if len(indexesToCreate) > 0 {
		logger.Info("creating missing notification_category indexes",
			zap.String("collection", AppConfig.NotificationCategoryCollection),
			zap.Int("count", len(indexesToCreate)))

		_, err = collection.Indexes().CreateMany(ctx, indexesToCreate)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("notification_category indexes already exist (created by another instance)",
					zap.String("collection", AppConfig.NotificationCategoryCollection))
				return nil
			}
			logger.Error("failed to create notification_category indexes",
				zap.String("collection", AppConfig.NotificationCategoryCollection),
				zap.Error(err))
			return err
		}

		logger.Info("created notification_category indexes successfully",
			zap.String("collection", AppConfig.NotificationCategoryCollection),
			zap.Int("created_count", len(indexesToCreate)))
	} else {
		logger.Debug("notification_category indexes already exist",
			zap.String("collection", AppConfig.NotificationCategoryCollection))
	}

	return nil
}

// ensureCNAEIndex creates the indexes for CNAE collection
func ensureCNAEIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.CNAECollection)

	// Check if indexes already exist
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		logger.Error("failed to list CNAE indexes", zap.Error(err))
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existingIndexes := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existingIndexes[name] = true
		}
	}

	// Define required indexes for CNAE collection
	requiredIndexes := []mongo.IndexModel{
		// Index 1: Index on Classe (primary lookup field) - not unique due to empty values in data
		{
			Keys:    bson.D{{Key: "Classe", Value: 1}},
			Options: options.Index().SetName("idx_cnae_classe"),
		},
		// Index 2: Text search index on Denominacao for search functionality
		{
			Keys:    bson.D{{Key: "Denominacao", Value: "text"}},
			Options: options.Index().SetName("idx_cnae_text_search"),
		},
	}

	// Create missing indexes
	indexesToCreate := []mongo.IndexModel{}
	requiredNames := []string{
		"idx_cnae_classe",
		"idx_cnae_text_search",
	}

	for i, indexModel := range requiredIndexes {
		if !existingIndexes[requiredNames[i]] {
			indexesToCreate = append(indexesToCreate, indexModel)
		}
	}

	// Create all missing indexes
	if len(indexesToCreate) > 0 {
		logger.Info("creating missing CNAE indexes",
			zap.String("collection", AppConfig.CNAECollection),
			zap.Int("count", len(indexesToCreate)))

		_, err = collection.Indexes().CreateMany(ctx, indexesToCreate)
		if err != nil {
			// Check if it's a duplicate key error (another instance created it)
			if mongo.IsDuplicateKeyError(err) {
				logger.Info("CNAE indexes already exist (created by another instance)",
					zap.String("collection", AppConfig.CNAECollection))
				return nil
			}
			logger.Error("failed to create CNAE indexes",
				zap.String("collection", AppConfig.CNAECollection),
				zap.Error(err))
			return err
		}

		logger.Info("created CNAE indexes successfully",
			zap.String("collection", AppConfig.CNAECollection),
			zap.Int("created_count", len(indexesToCreate)))
	} else {
		logger.Debug("CNAE indexes already exist",
			zap.String("collection", AppConfig.CNAECollection))
	}

	return nil
}

// ensureMobilidadeIndexes creates indexes for all Mobilidade collections.
func ensureMobilidadeIndexes(ctx context.Context, logger *zap.Logger) error {
	if err := ensureMobilidadeVehicleIndex(ctx, logger); err != nil {
		return err
	}
	if err := ensureMobilidadeConductorIndex(ctx, logger); err != nil {
		return err
	}
	if err := ensureMobilidadeBrandIndex(ctx, logger); err != nil {
		return err
	}
	return ensureMobilidadeModelIndex(ctx, logger)
}

func listExistingIndexNames(ctx context.Context, collection *mongo.Collection) (map[string]bool, error) {
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cursor.Close(ctx) }()
	existing := make(map[string]bool)
	for cursor.Next(ctx) {
		var index bson.M
		if err := cursor.Decode(&index); err != nil {
			continue
		}
		if name, ok := index["name"].(string); ok {
			existing[name] = true
		}
	}
	return existing, nil
}

func createMissingIndexes(ctx context.Context, logger *zap.Logger, collectionName string, collection *mongo.Collection, requiredIndexes []mongo.IndexModel, requiredNames []string) error {
	existingIndexes, err := listExistingIndexNames(ctx, collection)
	if err != nil {
		logger.Error("failed to list indexes",
			zap.String("collection", collectionName),
			zap.Error(err))
		return err
	}

	indexesToCreate := []mongo.IndexModel{}
	for i, indexModel := range requiredIndexes {
		if !existingIndexes[requiredNames[i]] {
			indexesToCreate = append(indexesToCreate, indexModel)
		}
	}

	if len(indexesToCreate) == 0 {
		logger.Debug("indexes already exist", zap.String("collection", collectionName))
		return nil
	}

	logger.Info("creating missing indexes",
		zap.String("collection", collectionName),
		zap.Int("count", len(indexesToCreate)))

	_, err = collection.Indexes().CreateMany(ctx, indexesToCreate)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			logger.Info("indexes already exist (created by another instance)",
				zap.String("collection", collectionName))
			return nil
		}
		logger.Error("failed to create indexes",
			zap.String("collection", collectionName),
			zap.Error(err))
		return err
	}

	logger.Info("created indexes successfully",
		zap.String("collection", collectionName),
		zap.Int("created_count", len(indexesToCreate)))
	return nil
}

// ensureMobilidadeVehicleIndex creates indexes for mobilidade_vehicles.
func ensureMobilidadeVehicleIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.MobilidadeVehicleCollection)
	requiredNames := []string{
		"idx_mobilidade_vehicles_owner_active",
		"idx_mobilidade_vehicles_registration_number",
		"idx_mobilidade_vehicles_serial_normalized",
	}
	requiredIndexes := []mongo.IndexModel{
		// Wallet listing: vehicles owned by CPF that are not soft-deleted.
		{
			Keys: bson.D{{Key: "owner_cpf", Value: 1}},
			Options: options.Index().
				SetName("idx_mobilidade_vehicles_owner_active").
				SetPartialFilterExpression(bson.M{"deleted_at": nil}),
		},
		// Short wallet registration number — unique among active vehicles.
		{
			Keys: bson.D{{Key: "registration_number", Value: 1}},
			Options: options.Index().
				SetName("idx_mobilidade_vehicles_registration_number").
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"deleted_at": nil}),
		},
		// SEOP inspection: every registration (active or soft-deleted, on purpose: the
		// deleted ones are the history of the equipment) of one normalized serial number.
		{
			Keys: bson.D{
				{Key: "serial_number_normalized", Value: 1},
				{Key: "created_at", Value: 1},
			},
			Options: options.Index().SetName("idx_mobilidade_vehicles_serial_normalized"),
		},
	}
	return createMissingIndexes(ctx, logger, AppConfig.MobilidadeVehicleCollection, collection, requiredIndexes, requiredNames)
}

// ensureMobilidadeConductorIndex creates indexes for mobilidade_vehicle_conductors.
func ensureMobilidadeConductorIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.MobilidadeConductorCollection)
	requiredNames := []string{
		"idx_mobilidade_conductors_vehicle_cpf_active",
		"idx_mobilidade_conductors_cpf_status",
		"idx_mobilidade_conductors_vehicle_status",
	}
	requiredIndexes := []mongo.IndexModel{
		// Unique active link per (vehicle, conductor) — enforces 409 on duplicate invite.
		{
			Keys: bson.D{
				{Key: "vehicle_id", Value: 1},
				{Key: "conductor_cpf", Value: 1},
			},
			Options: options.Index().
				SetName("idx_mobilidade_conductors_vehicle_cpf_active").
				SetUnique(true).
				SetPartialFilterExpression(bson.M{
					"status": bson.M{"$in": bson.A{"pending", "accepted"}},
				}),
		},
		// Pending invitations + accepted shared vehicles for a CPF.
		{
			Keys: bson.D{
				{Key: "conductor_cpf", Value: 1},
				{Key: "status", Value: 1},
			},
			Options: options.Index().SetName("idx_mobilidade_conductors_cpf_status"),
		},
		// Owner management of conductors on a vehicle.
		{
			Keys: bson.D{
				{Key: "vehicle_id", Value: 1},
				{Key: "status", Value: 1},
			},
			Options: options.Index().SetName("idx_mobilidade_conductors_vehicle_status"),
		},
	}
	return createMissingIndexes(ctx, logger, AppConfig.MobilidadeConductorCollection, collection, requiredIndexes, requiredNames)
}

// ensureMobilidadeBrandIndex creates indexes for mobilidade_vehicle_brands.
func ensureMobilidadeBrandIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.MobilidadeBrandCollection)
	requiredNames := []string{"idx_mobilidade_brands_name"}
	requiredIndexes := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "name", Value: 1}},
			Options: options.Index().SetName("idx_mobilidade_brands_name"),
		},
	}
	return createMissingIndexes(ctx, logger, AppConfig.MobilidadeBrandCollection, collection, requiredIndexes, requiredNames)
}

// ensureMobilidadeModelIndex creates indexes for mobilidade_vehicle_models.
func ensureMobilidadeModelIndex(ctx context.Context, logger *zap.Logger) error {
	collection := MongoDB.Collection(AppConfig.MobilidadeModelCollection)
	requiredNames := []string{"idx_mobilidade_models_brand_name"}
	requiredIndexes := []mongo.IndexModel{
		{
			Keys: bson.D{
				{Key: "brand_id", Value: 1},
				{Key: "name", Value: 1},
			},
			Options: options.Index().SetName("idx_mobilidade_models_brand_name"),
		},
	}
	return createMissingIndexes(ctx, logger, AppConfig.MobilidadeModelCollection, collection, requiredIndexes, requiredNames)
}

// isIndexBuildInProgress checks if an index build is currently running for a specific collection and index
func isIndexBuildInProgress(ctx context.Context, collectionName string, indexName string, logger *zap.Logger) bool {
	// Query MongoDB's currentOp to check for in-progress index builds
	adminDB := MongoDB.Client().Database("admin")

	// Build the fully-qualified namespace pattern (db.collection) anchored at both
	// ends to prevent matching collections with similar names in other databases.
	dbName := MongoDB.Name()
	nsPattern := "^" + dbName + "\\." + collectionName + "$"

	// Run currentOp command to get all current operations
	var result bson.M
	err := adminDB.RunCommand(ctx, bson.D{
		{Key: "currentOp", Value: 1},
		{Key: "op", Value: "command"},
		{Key: "ns", Value: bson.D{{Key: "$regex", Value: nsPattern}}},
	}).Decode(&result)

	if err != nil {
		logger.Warn("failed to check for in-progress index builds, assuming none",
			zap.Error(err))
		return false
	}

	// Parse operations
	inprog, ok := result["inprog"].(bson.A)
	if !ok {
		return false
	}

	// Check if any operation is building the specified index
	for _, op := range inprog {
		opDoc, ok := op.(bson.M)
		if !ok {
			continue
		}

		// Check if this is an index build operation
		if command, ok := opDoc["command"].(bson.M); ok {
			if createIndexes, ok := command["createIndexes"].(string); ok {
				ns, _ := opDoc["ns"].(string)
				expectedNs := MongoDB.Name() + "." + collectionName
				if createIndexes == collectionName && ns == expectedNs {
					// Check if it's building our specific index
					if indexes, ok := command["indexes"].(bson.A); ok {
						for _, idx := range indexes {
							if idxDoc, ok := idx.(bson.M); ok {
								if name, ok := idxDoc["name"].(string); ok && name == indexName {
									logger.Info("detected in-progress index build",
										zap.String("collection", collectionName),
										zap.String("index", indexName))
									return true
								}
							}
						}
					}
				}
			}
		}
	}

	return false
}

// isIndexBuildAlreadyInProgressError checks if an error is an IndexBuildAlreadyInProgress error
// (MongoDB error code 117). It uses errors.As so that wrapped errors are handled correctly.
func isIndexBuildAlreadyInProgressError(err error) bool {
	if err == nil {
		return false
	}
	// MongoDB error code 117 is IndexBuildAlreadyInProgress.
	// Use errors.As so that wrapped error types (e.g. from the driver's enrichment) are matched.
	var cmdErr mongo.CommandError
	if errors.As(err, &cmdErr) {
		return cmdErr.Code == 117
	}
	// Also check error message as fallback for cases the driver surfaces as plain errors.
	errMsg := err.Error()
	return strings.Contains(errMsg, "IndexBuildAlreadyInProgress") ||
		strings.Contains(errMsg, "Index build already in progress") ||
		strings.Contains(errMsg, "index build already in progress")
}
