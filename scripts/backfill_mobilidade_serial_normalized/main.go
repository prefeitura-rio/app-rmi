// Backfill serial_number_normalized on Mobilidade vehicles created before the field existed.
//
// Usage:
//
//	go run ./scripts/backfill_mobilidade_serial_normalized
//
// Idempotent: only vehicles without serial_number_normalized are touched, in _id order
// and in batches, so it can be re-run (or interrupted and resumed) safely. Soft-deleted
// vehicles are included on purpose: they are the history shown to the SEOP inspectors.
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const batchSize = 500

func main() {
	if err := config.LoadConfig(); err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}
	config.InitMongoDB()
	if config.MongoDB == nil {
		log.Fatal("Failed to initialize MongoDB")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	updated, err := backfill(ctx, config.MongoDB.Collection(config.AppConfig.MobilidadeVehicleCollection))
	if err != nil {
		log.Fatalf("backfill: %v", err)
	}
	fmt.Printf("done: %d vehicle(s) updated\n", updated)
}

func backfill(ctx context.Context, vehicles *mongo.Collection) (int64, error) {
	var updated int64
	var lastID primitive.ObjectID
	for {
		filter := bson.M{"serial_number_normalized": bson.M{"$exists": false}}
		if !lastID.IsZero() {
			filter["_id"] = bson.M{"$gt": lastID}
		}
		cursor, err := vehicles.Find(ctx, filter,
			options.Find().
				SetSort(bson.D{{Key: "_id", Value: 1}}).
				SetLimit(batchSize).
				SetProjection(bson.M{"serial_number": 1}))
		if err != nil {
			return updated, fmt.Errorf("find: %w", err)
		}
		var batch []struct {
			ID           primitive.ObjectID `bson:"_id"`
			SerialNumber string             `bson:"serial_number"`
		}
		if err := cursor.All(ctx, &batch); err != nil {
			return updated, fmt.Errorf("decode: %w", err)
		}
		if len(batch) == 0 {
			return updated, nil
		}

		writes := make([]mongo.WriteModel, 0, len(batch))
		for _, v := range batch {
			writes = append(writes, mongo.NewUpdateOneModel().
				SetFilter(bson.M{"_id": v.ID, "serial_number_normalized": bson.M{"$exists": false}}).
				SetUpdate(bson.M{"$set": bson.M{
					"serial_number_normalized": models.NormalizeVehicleSerialNumber(v.SerialNumber),
				}}))
		}
		res, err := vehicles.BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false))
		if err != nil {
			return updated, fmt.Errorf("bulk write: %w", err)
		}
		updated += res.ModifiedCount
		lastID = batch[len(batch)-1].ID
		fmt.Printf("batch ok: %d total\n", updated)
	}
}
