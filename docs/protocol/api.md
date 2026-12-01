# Protocol Documentation
<a name="top"></a>

## Table of Contents

- [cost/v1/ingest.proto](#cost_v1_ingest-proto)
    - [ExampleMessage](#cost-v1-ExampleMessage)
    - [SendRequest](#cost-v1-SendRequest)
    - [SendResponse](#cost-v1-SendResponse)
  
    - [IngestService](#cost-v1-IngestService)
  
- [Scalar Value Types](#scalar-value-types)



<a name="cost_v1_ingest-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## cost/v1/ingest.proto



<a name="cost-v1-ExampleMessage"></a>

### ExampleMessage
ExampleMessage is a placeholder. The real data model replaces it in a later step.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| id | [string](#string) |  | id is a random ID per message. |
| sent_at | [google.protobuf.Timestamp](#google-protobuf-Timestamp) |  | sent_at is the time at which the agent sent the message. |
| text | [string](#string) |  | text is free text. |






<a name="cost-v1-SendRequest"></a>

### SendRequest
SendRequest is one message on the Send stream.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| example | [ExampleMessage](#cost-v1-ExampleMessage) |  | example is a placeholder message. |






<a name="cost-v1-SendResponse"></a>

### SendResponse
SendResponse is the answer of the collector when the stream ends.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| received | [uint64](#uint64) |  | received is the number of SendRequest messages the collector received on this stream. |





 

 

 


<a name="cost-v1-IngestService"></a>

### IngestService
IngestService receives data from cost-agent.

| Method Name | Request Type | Response Type | Description |
| ----------- | ------------ | ------------- | ------------|
| Send | [SendRequest](#cost-v1-SendRequest) stream | [SendResponse](#cost-v1-SendResponse) | Send opens a client stream. The agent sends messages until it closes the stream. The collector answers once, when the stream ends. |

 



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

