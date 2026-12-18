package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"time"
)

func main() {
	n := flag.Int("n", 10000, "Number of synthetic TelemetryEvent records to generate")
	outPath := flag.String("out", "examples/telemetry/out/telemetry_10000.json", "Output JSON path")
	flag.Parse()

	rng := rand.New(rand.NewSource(42))
	sources := []string{"RACK", "EDGE", "GATEWAY", "CHILLER"}
	batches := []string{"RUN-2026-W09", "RUN-2026-W10", "RUN-2026-W11", "RUN-2026-W12"}
	envs := []string{"prod", "staging", "canary"}
	catLabels := []string{"OK", "OK", "OK", "WARN", "CRIT"}
	notes := []string{
		"Thermal spike detected on intake sensor",
		"Scheduled firmware calibration complete",
		"Transient voltage drop recovered",
		"Fan RPM drift above nominal threshold",
	}

	baseTime := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	events := make([]map[string]any, 0, *n)

	for i := 0; i < *n; i++ {
		uuid := fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x",
			rng.Uint32(), rng.Uint32()&0xFFFF, rng.Uint32()&0x0FFF, rng.Uint32()&0x0FFF, rng.Uint64()&0xFFFFFFFFFFFF)
		classID := 1000 + rng.Intn(50)
		instID := 1 + rng.Intn(12)
		src := sources[rng.Intn(len(sources))]
		entID := fmt.Sprintf("S-%04d", rng.Intn(400))
		ts := baseTime.Add(time.Duration(rng.Intn(14*24*60)) * time.Minute)

		anns := map[string]any{
			"env":    envs[rng.Intn(len(envs))],
			"region": "us-east-1",
		}
		if i%20 == 0 {
			anns["tier"] = "gold"
		}
		if i%50 == 0 {
			anns["incident"] = fmt.Sprintf("INC-%03d", i%5)
		}

		temp := 18.0 + rng.Float64()*70.0
		readings := []any{
			map[string]any{
				"metricCode":   "TEMP_C",
				"calibratedBy": "cal-service-v4.2@internal.local",
				"numeric": map[string]any{
					"value":       float32(temp),
					"unit":        "celsius",
					"uncertainty": 0.15,
				},
			},
			map[string]any{
				"metricCode":   "STATUS",
				"calibratedBy": "health-checker-v2.1@internal.local",
				"categorical": map[string]any{
					"label":       catLabels[rng.Intn(len(catLabels))],
					"description": "Automated health classification from edge controller polling loop",
				},
			},
		}
		if i%25 == 0 {
			readings = append(readings, map[string]any{
				"metricCode": "OPS_NOTE",
				"text": map[string]any{
					"note":     notes[rng.Intn(len(notes))],
					"language": "en-US",
				},
			})
		}

		rec := map[string]any{
			"eventId":          uuid,
			"batchGroup":       batches[rng.Intn(len(batches))],
			"groupInstance":    fmt.Sprintf("G%d-I%d", classID, instID),
			"groupClass":       fmt.Sprintf("G%d", classID),
			"recordedAt":       ts.Format(time.RFC3339),
			"createdAt":        ts.Add(2 * time.Second).Format(time.RFC3339),
			"updatedAt":        ts.Add(5 * time.Second).Format(time.RFC3339),
			"annotations":      anns,
			"readings":         readings,
			"createdBy":        "telemetry-ingestor-svc-prod-04",
			"updatedBy":        "telemetry-ingestor-svc-prod-04",
			"ingestPipeline":   "kafka-telemetry-raw-v3-partition-17",
			"ingestRegion":     "us-east-1a",
			"schemaVersion":    "telemetry.v1.TelemetryEvent@2026.03",
			"locale":           "en-US",
			"timezone":         "UTC",
			"traceId":          fmt.Sprintf("trace-%016x%016x", rng.Uint64(), rng.Uint64()),
			"spanId":           fmt.Sprintf("span-%016x", rng.Uint64()),
			"correlationId":    fmt.Sprintf("corr-%016x", rng.Uint64()),
			"sourceIp":         fmt.Sprintf("10.42.%d.%d", rng.Intn(255), rng.Intn(255)),
			"userAgent":        "telemetry-agent/4.8.1 (linux; arm64; kernel-6.8)",
			"rawPayloadJson":   `{"raw_adc":[1024,1029,1031,1028],"firmware":"4.8.1-rc2","bus":"i2c-0"}`,
			"checksumSha256":   fmt.Sprintf("%016x%016x%016x%016x", rng.Uint64(), rng.Uint64(), rng.Uint64(), rng.Uint64()),
			"legacyExternalId": fmt.Sprintf("LEG-TEL-%08d", i),
			"complianceTag":    "SOC2-TELEMETRY-RETENTION-7Y",
			"provenance": map[string]any{
				"collectorVersion": "4.8.1-collector",
				"network": map[string]any{
					"gatewayMac": fmt.Sprintf("52:54:00:%02x:%02x:%02x", rng.Intn(256), rng.Intn(256), rng.Intn(256)),
					"hopCount":   rng.Intn(8) + 1,
				},
			},
			"entity": map[string]any{
				"source":          src,
				"id":              entID,
				"displayName":     fmt.Sprintf("%s Sensor Assembly %s", src, entID),
				"description":     "High-density thermal and environmental telemetry assembly mounted in aisle B",
				"ownerEmail":      "dc-ops-oncall@example.com",
				"facilityAddress": "1400 Data Center Parkway, Building 3, Ashburn, VA 20147",
				"hardwareSerial":  fmt.Sprintf("HW-SN-2025-%06d", i%1000),
			},
		}
		if i%40 == 0 {
			rec["deleted"] = map[string]any{
				"userId": "ops-cleanup-bot",
				"reason": "duplicate ingest window",
				"at":     ts.Add(time.Hour).Format(time.RFC3339),
			}
		}
		events = append(events, rec)
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	raw, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, raw, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("Generated N=%d synthetic TelemetryEvent records -> %s (%d B, %.1f B/rec)\n",
		*n, *outPath, len(raw), float64(len(raw))/float64(*n))
}
