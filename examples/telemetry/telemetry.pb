
ÿ
google/protobuf/timestamp.protogoogle.protobuf";
	Timestamp
seconds (Rseconds
nanos (RnanosB…
com.google.protobufBTimestampProtoPZ2google.golang.org/protobuf/types/known/timestamppbø¢GPBªGoogle.Protobuf.WellKnownTypesbproto3
—
telemetry.prototelemetry.v1google/protobuf/timestamp.proto"Í	
TelemetryEvent
event_id (	ReventId
batch_group (	R
batchGroup%
group_instance (	RgroupInstance
group_class (	R
groupClass,
entity (2.telemetry.v1.EntityRentity;
recorded_at (2.google.protobuf.TimestampR
recordedAt9

created_at (2.google.protobuf.TimestampR	createdAt9

updated_at (2.google.protobuf.TimestampR	updatedAt2
deleted	 (2.telemetry.v1.AuditStampRdeletedO
annotations
 (2-.telemetry.v1.TelemetryEvent.AnnotationsEntryRannotations1
readings (2.telemetry.v1.ReadingRreadings

created_by (	R	createdBy

updated_by (	R	updatedBy'
ingest_pipeline (	RingestPipeline#
ingest_region (	RingestRegion%
schema_version (	RschemaVersion
locale (	Rlocale
timezone (	Rtimezone
trace_id (	RtraceId
span_id (	RspanId%
correlation_id (	RcorrelationId
	source_ip (	RsourceIp

user_agent (	R	userAgent(
raw_payload_json (	RrawPayloadJson'
checksum_sha256 (	RchecksumSha256,
legacy_external_id (	RlegacyExternalId%
compliance_tag (	RcomplianceTag8

provenance (2.telemetry.v1.ProvenanceR
provenance>
AnnotationsEntry
key (	Rkey
value (	Rvalue:8"o

Provenance4
network (2.telemetry.v1.NetworkRouteRnetwork+
collector_version (	RcollectorVersion"L
NetworkRoute
gateway_mac (	R
gatewayMac
	hop_count (RhopCount"ê
Entity
source (	Rsource
id (	Rid!
display_name (	RdisplayName 
description (	Rdescription
owner_email (	R
ownerEmail)
facility_address (	RfacilityAddress'
hardware_serial (	RhardwareSerial"i

AuditStamp
user_id (	RuserId
reason (	Rreason*
at (2.google.protobuf.TimestampRat"ú
Reading
metric_code (	R
metricCode#
calibrated_by (	RcalibratedBy6
numeric (2.telemetry.v1.NumericReadingRnumericB
categorical (2 .telemetry.v1.CategoricalReadingRcategorical-
text (2.telemetry.v1.TextReadingRtext"\
NumericReading
value (Rvalue
unit (	Runit 
uncertainty (Runcertainty"L
CategoricalReading
label (	Rlabel 
description (	Rdescription"=
TextReading
note (	Rnote
language (	Rlanguagebproto3