package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestBeaconPublicationReceipt(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	publication := beaconPublication{
		SourceRepository: "111111111111.dkr.ecr.us-east-1.amazonaws.com/sample",
		Deployment:       "container",
		PolicyRevision:   "review-2",
		EvidenceDigest:   digest,
	}
	input := beaconOperationInput{project: "weather", requestID: "build-17", digest: digest, publication: publication}
	receipt := map[string]any{
		"project": "weather", "request_id": "build-17", "digest": digest,
		"operation_id": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "status": "admitted",
		"publication": publication,
	}
	var out bytes.Buffer
	data, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBeaconOperation(&out, "submit", input, http.StatusCreated, data); err != nil {
		t.Fatal(err)
	}
	delete(receipt, "publication")
	data, err = json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBeaconOperation(&out, "submit", input, http.StatusOK, data); err == nil {
		t.Fatal("accepted a replay receipt without its original publication")
	}
}
