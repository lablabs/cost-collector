// Package api serves the HTTP APIs of the collector: the external API (/api/v1/external, Grafana and
// other services) and the public API (/api/v1/public, the UI). Each API has its own token verifier.
// The external API serves the cost allocation routes; the public API has none in v1.
//
//	@title						Cost Collector API
//	@version					1
//	@description				HTTP APIs of the cost collector: /external for services, /public for the UI.
//	@BasePath					/api/v1
//
//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				Bearer <JWT>
package api
