package evidence

// PromQL behind the proxy-level evidence. Waypoint metrics filter on
// destination_canonical_service: an HTTPRoute attached to a Service
// rewrites destination_service_name to its backend's (spec 7.3). Mirrored
// requests get no istio_requests_total series, so the mirror count is the
// waypoint's request count to the matching-v2 cluster, which only the
// mirror calls. At 2 to 3 matches a minute some minutes have none, so the
// ETAs look back 3.
const (
	queryETAP50    = `histogram_quantile(0.5, sum by (le, version) (rate(matching_pickup_eta_seconds_bucket[3m])))`
	queryMirrored  = `sum(rate(envoy_cluster_upstream_rq_total{cluster_name=~"inbound-vip\\|80\\|http\\|matching-v2\\..+"}[1m]))*60`
	queryRetries   = `sum(rate(envoy_cluster_upstream_rq_retry{cluster_name=~".*matching.*"}[1m]))*60`
	queryEjections = `sum(envoy_cluster_outlier_detection_ejections_active{cluster_name=~".*matching.*"})`
	query4xx       = `sum(rate(istio_requests_total{reporter="waypoint",response_code=~"4.."}[1m]))*60`
	query5xx       = `sum(rate(istio_requests_total{reporter="waypoint",response_code=~"5.."}[1m]))*60`
)
