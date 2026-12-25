// The disposable kind node runs this local gRPC provider. The real Secrets
// Store CSI driver delivers the test certificates using the example aliases
// and modes. There are no cloud credentials or network listeners.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"google.golang.org/grpc"
	pb "sigs.k8s.io/secrets-store-csi-driver/provider/v1alpha1"
	"sigs.k8s.io/yaml"
)

const fixtureDir = "/gantry-pki"

type provider struct {
	pb.UnimplementedCSIDriverProviderServer
}

func main() {
	socket, err := net.Listen("unix", "/var/run/secrets-store-csi-providers/gantry-test.sock")
	if err != nil {
		log.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterCSIDriverProviderServer(server, &provider{})
	log.Fatal(server.Serve(socket))
}

func (*provider) Version(context.Context, *pb.VersionRequest) (*pb.VersionResponse, error) {
	return &pb.VersionResponse{Version: "v1alpha1", RuntimeName: "gantry-test", RuntimeVersion: "1.0.0"}, nil
}

func (*provider) Mount(_ context.Context, request *pb.MountRequest) (*pb.MountResponse, error) {
	var attrs map[string]string
	if err := json.Unmarshal([]byte(request.GetAttributes()), &attrs); err != nil {
		return nil, errors.New("invalid CSI mount attributes")
	}
	role := map[string]string{"gantry-hub": "hub", "controller-0": "dev-0", "controller-1": "dev-1"}[attrs["csi.storage.k8s.io/pod.namespace"]]
	if role == "" || attrs["clientID"] != "fixture-"+role {
		return nil, errors.New("unexpected test identity")
	}
	var definitions struct{ Array []string }
	if err := yaml.Unmarshal([]byte(attrs["objects"]), &definitions); err != nil || len(definitions.Array) != 3 {
		return nil, errors.New("expected three test objects")
	}
	// Only dev-1 changes. Read the requested phase once for the entire mount.
	directory := role
	var broken bool
	if role == "dev-1" {
		phase, err := os.ReadFile(filepath.Join(fixtureDir, "phase"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		switch strings.TrimSpace(string(phase)) {
		case "broken":
			broken = true
		case "issued":
			directory = "replacement"
		}
	}
	expected := map[string]string{
		"tls.crt": "gantry-" + role + "-chain",
		"tls.key": "gantry-" + role + "-private-key",
		"ca.crt":  "gantry-hub-trust",
	}
	if role == "hub" {
		expected["ca.crt"] = "gantry-controllers-trust"
	}
	response := &pb.MountResponse{}
	for _, definition := range definitions.Array {
		var item map[string]string
		if err := yaml.UnmarshalStrict([]byte(definition), &item); err != nil {
			return nil, err
		}
		name := item["objectAlias"]
		object, ok := expected[name]
		if !ok || item["objectType"] != "secret" || item["objectName"] != object {
			return nil, errors.New("unexpected test object or alias")
		}
		delete(expected, name)
		mode, err := strconv.ParseUint(item["filePermission"], 8, 9)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(filepath.Join(fixtureDir, directory, name))
		if err != nil {
			return nil, err
		}
		if broken && name == "tls.key" {
			data = []byte("invalid")
		}
		response.Files = append(response.Files, &pb.File{Path: name, Mode: int32(mode), Contents: data})
		response.ObjectVersion = append(response.ObjectVersion, &pb.ObjectVersion{Id: object, Version: fmt.Sprintf("%x", sha256.Sum256(data))})
	}
	return response, nil
}
