# Protocol Documentation
<a name="top"></a>

## Table of Contents

- [cost/authz/v1/authorizer.proto](#cost_authz_v1_authorizer-proto)
    - [AuthorizeRequest](#cost-authz-v1-AuthorizeRequest)
    - [AuthorizeRequest.ContextEntry](#cost-authz-v1-AuthorizeRequest-ContextEntry)
    - [AuthorizeResponse](#cost-authz-v1-AuthorizeResponse)
    - [AuthorizeResponse.AttributesEntry](#cost-authz-v1-AuthorizeResponse-AttributesEntry)
  
    - [Api](#cost-authz-v1-Api)
    - [Decision](#cost-authz-v1-Decision)
    - [Transport](#cost-authz-v1-Transport)
  
    - [AuthorizerService](#cost-authz-v1-AuthorizerService)
  
- [cost/v1/ingest.proto](#cost_v1_ingest-proto)
    - [NamespaceInfo](#cost-v1-NamespaceInfo)
    - [NamespaceInfo.LabelsEntry](#cost-v1-NamespaceInfo-LabelsEntry)
    - [NodeUsage](#cost-v1-NodeUsage)
    - [NodeUsage.AllocatableEntry](#cost-v1-NodeUsage-AllocatableEntry)
    - [NodeUsage.CapacityEntry](#cost-v1-NodeUsage-CapacityEntry)
    - [NodeUsage.LabelsEntry](#cost-v1-NodeUsage-LabelsEntry)
    - [PodUsage](#cost-v1-PodUsage)
    - [PodUsage.LabelsEntry](#cost-v1-PodUsage-LabelsEntry)
    - [PodUsage.LimitsEntry](#cost-v1-PodUsage-LimitsEntry)
    - [PodUsage.RequestsEntry](#cost-v1-PodUsage-RequestsEntry)
    - [ReportRequest](#cost-v1-ReportRequest)
    - [ReportResponse](#cost-v1-ReportResponse)
    - [Workload](#cost-v1-Workload)
  
    - [EndReason](#cost-v1-EndReason)
  
    - [IngestService](#cost-v1-IngestService)
  
- [Scalar Value Types](#scalar-value-types)



<a name="cost_authz_v1_authorizer-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## cost/authz/v1/authorizer.proto



<a name="cost-authz-v1-AuthorizeRequest"></a>

### AuthorizeRequest
AuthorizeRequest asks for the decision about one token.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| token | [string](#string) |  | token is the bearer token as the client sent it. |
| api | [Api](#cost-authz-v1-Api) |  | api is the API that received the token. |
| transport | [Transport](#cost-authz-v1-Transport) |  | transport is the way the token reached the collector. |
| context | [AuthorizeRequest.ContextEntry](#cost-authz-v1-AuthorizeRequest-ContextEntry) | repeated | context has optional facts, for example cluster_id. It can be empty. |






<a name="cost-authz-v1-AuthorizeRequest-ContextEntry"></a>

### AuthorizeRequest.ContextEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [string](#string) |  |  |






<a name="cost-authz-v1-AuthorizeResponse"></a>

### AuthorizeResponse
AuthorizeResponse is the decision and the identity behind the token.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| decision | [Decision](#cost-authz-v1-Decision) |  | decision is allow or deny. |
| tenant_ids | [string](#string) | repeated | tenant_ids are the tenants of the token. They are required with ALLOW. |
| subject | [string](#string) |  | subject is who uses the token. The collector uses it for logs. |
| token_id | [string](#string) |  | token_id is a stable ID of the token. It is for logs. It is never the secret. |
| expires_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | expires_at is the end of the token. Empty means no end. |
| cache_ttl | [google.protobuf.Duration](#google-protobuf-Duration) |  | cache_ttl is how long the collector can reuse this answer. Empty or 0 means no reuse. |
| attributes | [AuthorizeResponse.AttributesEntry](#cost-authz-v1-AuthorizeResponse-AttributesEntry) | repeated | attributes are extra attributes. The collector logs none of them in v1. |
| reason | [string](#string) |  | reason is for the collector log only. The collector never sends it to the client. |






<a name="cost-authz-v1-AuthorizeResponse-AttributesEntry"></a>

### AuthorizeResponse.AttributesEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [string](#string) |  |  |





 


<a name="cost-authz-v1-Api"></a>

### Api
Api is the collector API that received the token.

| Name | Number | Description |
| ---- | ------ | ----------- |
| API_UNSPECIFIED | 0 | API_UNSPECIFIED is not a valid API. The authorizer denies it. |
| API_INGEST | 1 | API_INGEST is the agent report API. |
| API_ANALYTICS | 2 | API_ANALYTICS is the HTTP API under /api/v1/analytics/. |
| API_DATA | 3 | API_DATA is the HTTP API under /api/v1/data/. |



<a name="cost-authz-v1-Decision"></a>

### Decision
Decision is the answer of the authorizer.

| Name | Number | Description |
| ---- | ------ | ----------- |
| DECISION_UNSPECIFIED | 0 | DECISION_UNSPECIFIED is treated as deny. |
| DECISION_ALLOW | 1 | DECISION_ALLOW lets the request pass. |
| DECISION_DENY | 2 | DECISION_DENY rejects the request. |



<a name="cost-authz-v1-Transport"></a>

### Transport
Transport is the way the token reached the collector.

| Name | Number | Description |
| ---- | ------ | ----------- |
| TRANSPORT_UNSPECIFIED | 0 | TRANSPORT_UNSPECIFIED is an unknown transport. |
| TRANSPORT_GRPC | 1 | TRANSPORT_GRPC is a gRPC call. |
| TRANSPORT_NATS | 2 | TRANSPORT_NATS is a NATS login. |
| TRANSPORT_HTTP | 3 | TRANSPORT_HTTP is an HTTP request. |


 

 


<a name="cost-authz-v1-AuthorizerService"></a>

### AuthorizerService
AuthorizerService decides if a bearer token may use one API of cost-collector.

| Method Name | Request Type | Response Type | Description |
| ----------- | ------------ | ------------- | ------------|
| Authorize | [AuthorizeRequest](#cost-authz-v1-AuthorizeRequest) | [AuthorizeResponse](#cost-authz-v1-AuthorizeResponse) | Authorize returns the decision for one token and one API. |

 



<a name="cost_v1_ingest-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## cost/v1/ingest.proto



<a name="cost-v1-NamespaceInfo"></a>

### NamespaceInfo
NamespaceInfo describes one Namespace.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| uid | [string](#string) |  | uid is the UID of the Namespace. |
| name | [string](#string) |  | name is the name of the Namespace. |
| labels | [NamespaceInfo.LabelsEntry](#cost-v1-NamespaceInfo-LabelsEntry) | repeated | labels are the labels of the Namespace. |






<a name="cost-v1-NamespaceInfo-LabelsEntry"></a>

### NamespaceInfo.LabelsEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [string](#string) |  |  |






<a name="cost-v1-NodeUsage"></a>

### NodeUsage
NodeUsage is the run time of one Node in the window.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| uid | [string](#string) |  | uid is the UID of the Node. |
| name | [string](#string) |  | name is the name of the Node. |
| provider_id | [string](#string) |  | provider_id is the provider ID of the Node. |
| labels | [NodeUsage.LabelsEntry](#cost-v1-NodeUsage-LabelsEntry) | repeated | labels are the labels of the Node. |
| capacity | [NodeUsage.CapacityEntry](#cost-v1-NodeUsage-CapacityEntry) | repeated | capacity is the capacity of the Node. |
| allocatable | [NodeUsage.AllocatableEntry](#cost-v1-NodeUsage-AllocatableEntry) | repeated | allocatable is the allocatable resources of the Node. |
| created_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | created_at is the start of the Node run time. |
| ended_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | ended_at is the end of the Node run time. It is unset while the Node runs. |
| run_seconds | [uint32](#uint32) |  | run_seconds is the run time of the Node in the window. |






<a name="cost-v1-NodeUsage-AllocatableEntry"></a>

### NodeUsage.AllocatableEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [int64](#int64) |  |  |






<a name="cost-v1-NodeUsage-CapacityEntry"></a>

### NodeUsage.CapacityEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [int64](#int64) |  |  |






<a name="cost-v1-NodeUsage-LabelsEntry"></a>

### NodeUsage.LabelsEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [string](#string) |  |  |






<a name="cost-v1-PodUsage"></a>

### PodUsage
PodUsage is the run time of one Pod in the window.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| uid | [string](#string) |  | uid is the UID of the Pod. |
| namespace | [string](#string) |  | namespace is the namespace of the Pod. |
| name | [string](#string) |  | name is the name of the Pod. |
| labels | [PodUsage.LabelsEntry](#cost-v1-PodUsage-LabelsEntry) | repeated | labels are the labels of the Pod. |
| node_name | [string](#string) |  | node_name is the name of the Node of the Pod. |
| node_uid | [string](#string) |  | node_uid is the UID of the Node. It is empty when the agent does not know the Node. |
| workload | [Workload](#cost-v1-Workload) |  | workload is the controller owner of the Pod. |
| requests | [PodUsage.RequestsEntry](#cost-v1-PodUsage-RequestsEntry) | repeated | requests are the effective requests. CPU is in millicores, other values in base units. |
| limits | [PodUsage.LimitsEntry](#cost-v1-PodUsage-LimitsEntry) | repeated | limits are the effective limits, in the same units as requests. |
| qos_class | [string](#string) |  | qos_class is the QoS class of the Pod. |
| scheduled_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | scheduled_at is the start of the Pod run time. |
| ended_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | ended_at is the end of the Pod run time. It is unset while the Pod runs. |
| end_reason | [EndReason](#cost-v1-EndReason) |  | end_reason tells why the Pod run ended. |
| run_seconds | [uint32](#uint32) |  | run_seconds is the run time of the Pod in the window. |






<a name="cost-v1-PodUsage-LabelsEntry"></a>

### PodUsage.LabelsEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [string](#string) |  |  |






<a name="cost-v1-PodUsage-LimitsEntry"></a>

### PodUsage.LimitsEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [int64](#int64) |  |  |






<a name="cost-v1-PodUsage-RequestsEntry"></a>

### PodUsage.RequestsEntry



| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| key | [string](#string) |  |  |
| value | [int64](#int64) |  |  |






<a name="cost-v1-ReportRequest"></a>

### ReportRequest
ReportRequest is one chunk of the report of one window.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| window_start | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | window_start is the start of the window (inclusive). |
| window_end | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | window_end is the end of the window (exclusive). |
| observed_from | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | observed_from is the agent start time, when it is later than window_start. |
| observed_to | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | observed_to is window_end, or the shutdown time of the agent. |
| computed_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | computed_at is the row version. The latest value wins. |
| agent_session | [string](#string) |  | agent_session is a random ID. It is new at each agent start. |
| agent_version | [string](#string) |  | agent_version is the version of the agent. |
| chunk_index | [uint32](#uint32) |  | chunk_index is the 0-based index of this chunk. |
| chunk_count | [uint32](#uint32) |  | chunk_count is the number of chunks of the report. It is at least 1. |
| cluster_id | [string](#string) |  | cluster_id is the UID of the kube-system namespace of the sending cluster. |
| cluster_name | [string](#string) |  | cluster_name is the display name of the cluster, at most 128 characters. |
| environment | [string](#string) |  | environment is reserved for a later design; v1 agents leave it empty. |
| nodes | [NodeUsage](#cost-v1-NodeUsage) | repeated | nodes are the Node rows. Only chunk 0 has them. |
| namespaces | [NamespaceInfo](#cost-v1-NamespaceInfo) | repeated | namespaces are the Namespace rows. Only chunk 0 has them. |
| pods | [PodUsage](#cost-v1-PodUsage) | repeated | pods are the Pod rows of this chunk. |






<a name="cost-v1-ReportResponse"></a>

### ReportResponse
ReportResponse is the ack of one report chunk.






<a name="cost-v1-Workload"></a>

### Workload
Workload is the controller owner of a Pod.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| kind | [string](#string) |  | kind is the kind of the owner. |
| name | [string](#string) |  | name is the name of the owner. |





 


<a name="cost-v1-EndReason"></a>

### EndReason
EndReason tells why a Pod run ended.

| Name | Number | Description |
| ---- | ------ | ----------- |
| END_REASON_UNSPECIFIED | 0 | END_REASON_UNSPECIFIED means the Pod has not ended. |
| END_REASON_SUCCEEDED | 1 | END_REASON_SUCCEEDED means the Pod phase is Succeeded. |
| END_REASON_FAILED | 2 | END_REASON_FAILED means the Pod phase is Failed. |
| END_REASON_DELETED | 3 | END_REASON_DELETED means the Pod was deleted while it ran. |


 

 


<a name="cost-v1-IngestService"></a>

### IngestService
IngestService receives data from cost-agent.

| Method Name | Request Type | Response Type | Description |
| ----------- | ------------ | ------------- | ------------|
| Report | [ReportRequest](#cost-v1-ReportRequest) | [ReportResponse](#cost-v1-ReportResponse) | Report sends one chunk of the report of one window. The response is the ack. |

 



## Scalar Value Types

| .proto Type | Notes | C++ | Java | Python | Go | C# | PHP | Ruby |
| ----------- | ----- | --- | ---- | ------ | -- | -- | --- | ---- |
| <a name="double" /> double |  | double | double | float | float64 | double | float | Float |
| <a name="float" /> float |  | float | float | float | float32 | float | float | Float |
| <a name="int32" /> int32 | Uses variable-length encoding. Inefficient for encoding negative numbers – if your field is likely to have negative values, use sint32 instead. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="int64" /> int64 | Uses variable-length encoding. Inefficient for encoding negative numbers – if your field is likely to have negative values, use sint64 instead. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="uint32" /> uint32 | Uses variable-length encoding. | uint32 | int | int/long | uint32 | uint | integer | Bignum or Fixnum (as required) |
| <a name="uint64" /> uint64 | Uses variable-length encoding. | uint64 | long | int/long | uint64 | ulong | integer/string | Bignum or Fixnum (as required) |
| <a name="sint32" /> sint32 | Uses variable-length encoding. Signed int value. These more efficiently encode negative numbers than regular int32s. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="sint64" /> sint64 | Uses variable-length encoding. Signed int value. These more efficiently encode negative numbers than regular int64s. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="fixed32" /> fixed32 | Always four bytes. More efficient than uint32 if values are often greater than 2^28. | uint32 | int | int | uint32 | uint | integer | Bignum or Fixnum (as required) |
| <a name="fixed64" /> fixed64 | Always eight bytes. More efficient than uint64 if values are often greater than 2^56. | uint64 | long | int/long | uint64 | ulong | integer/string | Bignum |
| <a name="sfixed32" /> sfixed32 | Always four bytes. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="sfixed64" /> sfixed64 | Always eight bytes. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="bool" /> bool |  | bool | boolean | boolean | bool | bool | boolean | TrueClass/FalseClass |
| <a name="string" /> string | A string must always contain UTF-8 encoded or 7-bit ASCII text. | string | String | str/unicode | string | string | string | String (UTF-8) |
| <a name="bytes" /> bytes | May contain any arbitrary sequence of bytes. | string | ByteString | str | []byte | ByteString | string | String (ASCII-8BIT) |

