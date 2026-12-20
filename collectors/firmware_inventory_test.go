// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Asama Inc.

package collectors

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stmcginnis/gofish"
)

const fwCollection = "/redfish/v1/UpdateService/FirmwareInventory"

// firmwareBMC serves a system and an UpdateService. docs adds or overrides
// documents, keyed by request URI (path and query). A nil value answers 500.
func firmwareBMC(t *testing.T, docs map[string]*string) *gofish.APIClient {
	t.Helper()
	s := func(v string) *string { return &v }
	all := map[string]*string{
		"/redfish/v1/":              s(`{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"/redfish/v1/Systems"},"UpdateService":{"@odata.id":"/redfish/v1/UpdateService"}}`),
		"/redfish/v1/Systems":       s(`{"@odata.id":"/redfish/v1/Systems","Members":[{"@odata.id":"/redfish/v1/Systems/1"}],"Members@odata.count":1}`),
		"/redfish/v1/Systems/1":     s(`{"@odata.id":"/redfish/v1/Systems/1","Id":"1","Model":"M","Manufacturer":"V"}`),
		"/redfish/v1/UpdateService": s(`{"@odata.id":"/redfish/v1/UpdateService","Id":"UpdateService","FirmwareInventory":{"@odata.id":"` + fwCollection + `"}}`),
	}
	for i := 1; i <= 3; i++ {
		all[fmt.Sprintf("%s/FW%d", fwCollection, i)] = s(fmt.Sprintf(
			`{"@odata.id":"%s/FW%d","Id":"FW%d","Name":"Firmware %d","Version":"1.%d"}`, fwCollection, i, i, i, i))
	}
	for k, v := range docs {
		all[k] = v
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := all[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if body == nil {
			http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, *body)
	}))
	t.Cleanup(srv.Close)
	client, err := gofish.ConnectContext(context.Background(), gofish.ClientConfig{Endpoint: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func members(ids ...int) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, fmt.Sprintf(`{"@odata.id":"%s/FW%d"}`, fwCollection, id))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func ptr(s string) *string { return &s }

// scrapeFirmwareOnly runs CollectMetrics with every collector but firmware_inventory off.
func scrapeFirmwareOnly(t *testing.T, client *gofish.APIClient) string {
	t.Helper()
	c := NewCollector(client, map[string]bool{
		"processor": true, "memory": true, "pcie": true, "bmc": true, "storage": true,
		"network": true, "chassis": true, "thermal": true, "power": true, "sensors": true,
		"bios": true,
	}, false)
	c.Reset()
	if err := c.CollectMetrics("192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c.WritePrometheus(&out)
	// Keep only Redfish series; the process metrics make failure output unreadable.
	var kept []string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "redfish_") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

const fwSuccess = `redfish_inventory_exporter_collector_success{collector="firmware_inventory",target="192.0.2.10"}`

func TestFirmwareInventoryReportsSuccessWhenEverythingWasRead(t *testing.T) {
	text := scrapeFirmwareOnly(t, firmwareBMC(t, map[string]*string{
		fwCollection: ptr(`{"Members":` + members(1, 2, 3) + `,"Members@odata.count":3}`),
	}))
	if !strings.Contains(text, fwSuccess+" 1") {
		t.Fatalf("missing %q in:\n%s", fwSuccess+" 1", text)
	}
	if n := strings.Count(text, "redfish_firmware_inventory_info{"); n != 3 {
		t.Fatalf("want 3 firmware_inventory_info series, got %d:\n%s", n, text)
	}
}

func TestFirmwareInventoryMemberFailureKeepsTheOthersAndReportsDegraded(t *testing.T) {
	text := scrapeFirmwareOnly(t, firmwareBMC(t, map[string]*string{
		fwCollection:          ptr(`{"Members":` + members(1, 2, 3) + `,"Members@odata.count":3}`),
		fwCollection + "/FW2": nil,
	}))
	if n := strings.Count(text, "redfish_firmware_inventory_info{"); n != 2 {
		t.Fatalf("want the 2 readable members, got %d:\n%s", n, text)
	}
	if !strings.Contains(text, fwSuccess+" 0") {
		t.Fatalf("missing %q in:\n%s", fwSuccess+" 0", text)
	}
}

func TestFirmwareInventoryCollectionFailureReportsDegraded(t *testing.T) {
	text := scrapeFirmwareOnly(t, firmwareBMC(t, map[string]*string{
		fwCollection: nil,
	}))
	if !strings.Contains(text, fwSuccess+" 0") {
		t.Fatalf("missing %q in:\n%s", fwSuccess+" 0", text)
	}
}

// A BMC with no UpdateService has no firmware inventory to read. That is not a failure.
func TestFirmwareInventoryWithoutUpdateServiceIsNotAFailure(t *testing.T) {
	text := scrapeFirmwareOnly(t, firmwareBMC(t, map[string]*string{
		"/redfish/v1/": ptr(`{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"/redfish/v1/Systems"}}`),
	}))
	if !strings.Contains(text, fwSuccess+" 1") {
		t.Fatalf("missing %q in:\n%s", fwSuccess+" 1", text)
	}
}

// The fallback paths are guesses. When the UpdateService does not advertise them, a 404
// there means the BMC has no inventory, not that a read failed.
func TestFirmwareInventoryUnadvertisedFallback404IsNotAFailure(t *testing.T) {
	text := scrapeFirmwareOnly(t, firmwareBMC(t, map[string]*string{
		"/redfish/v1/UpdateService": ptr(`{"@odata.id":"/redfish/v1/UpdateService","Id":"UpdateService"}`),
	}))
	if !strings.Contains(text, fwSuccess+" 1") {
		t.Fatalf("missing %q in:\n%s", fwSuccess+" 1", text)
	}
}
