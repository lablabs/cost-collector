// Package api serves the HTTP APIs of the collector: the analytics API (/api/v1/analytics, Grafana and
// other services) and the data API (/api/v1/data, the UI). Each API has its own token verifier.
// The analytics API serves the cost allocation routes; the data API has none in v1.
//
//	@title						Cost Collector API
//	@version					1
//	@description				HTTP APIs of the cost collector: /analytics for dashboards and BI tools, /data for applications.
//	@BasePath					/api/v1
//
//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				Bearer <JWT>
package api
