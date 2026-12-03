// Package pricing loads EC2 prices into a price store.
//
// Storage boundary: PriceStore stores EC2 prices. ClickHouse implements it
// now (package pricing/clickhouse). Another implementation (PostgreSQL,
// Parquet on S3, ...) must:
//   - accept the same row twice without a second visible row, because the
//     jobs are at-least-once,
//   - answer the two "latest" questions from stored data only.
//
// The jobs never build queries. All SQL stays in the implementation package.
// SpotPrice and OnDemandPrice are plain structs in this package.
//
// AWS identity: the jobs use the default SDK credential chain only (IRSA,
// EKS Pod Identity, env or profile). They use one account and have no
// credential flags.
package pricing

import (
	"context"
	"time"
)

// SpotPrice is one spot price change of an instance type in one AZ ID.
type SpotPrice struct {
	Region, AZID, InstanceType, ProductDescription string
	Timestamp                                      time.Time
	PricePerHour                                   string // decimal as text, for example "0.0412000"; no float
	FetchedAt                                      time.Time
}

// OnDemandPrice is the on-demand price of one instance type from one price list publication.
type OnDemandPrice struct {
	Region, InstanceType, OperatingSystem, Tenancy, PublicationID, SKU string
	EffectiveFrom                                                      time.Time
	PricePerHour                                                       string
	FetchedAt                                                          time.Time
}

// PriceStore stores EC2 prices and answers where the next load must start.
type PriceStore interface {
	// LatestSpotTime returns the newest stored spot timestamp of the region.
	LatestSpotTime(ctx context.Context, region string) (time.Time, bool, error)
	// InsertSpotPrices stores spot price rows.
	InsertSpotPrices(ctx context.Context, rows []SpotPrice) error
	// OnDemandPublication returns the newest stored publication ID of the region.
	OnDemandPublication(ctx context.Context, region string) (string, bool, error)
	// InsertOnDemandPrices stores on-demand price rows.
	InsertOnDemandPrices(ctx context.Context, rows []OnDemandPrice) error
}
