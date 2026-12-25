// Package gantry provides the hub and outbound cluster controller in one binary.
package gantry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"go.yaml.in/yaml/v3"
)

// Replaced at release build time. It is also a chart render input.
var version = "0.1.0-dev"

const apiVersion = "gantry.dev/v1alpha1"

type Builder interface {
	WithArgs(...string) Builder
	Build(context.Context) (Runtime, error)
}
type Runtime interface{ Run(context.Context) error }

type app struct {
	args       []string
	mode       string
	hub        hubConfig
	controller controllerConfig
	enrollment enrollmentCommand
	update     updateCommand
	output     string
}

func New() Builder                             { return &app{} }
func (a *app) WithArgs(args ...string) Builder { a.args = slices.Clone(args); return a }

func digest(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func (a *app) Build(ctx context.Context) (Runtime, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(a.args) == 0 {
		return nil, errors.New("usage: gantry hub|controller|check|check-db|migrate -config FILE, gantry enroll -cluster ID -trust-domain DOMAIN -out PATH [-hub URL], gantry version, gantry upgrade [--list | --version VERSION], gantry export -out PATH")
	}
	*a = app{args: a.args, mode: a.args[0]}
	flags := flag.NewFlagSet("gantry "+a.mode, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var file string
	switch a.mode {
	case "hub", "controller", "check", "check-db", "migrate":
		flags.StringVar(&file, "config", "", "configuration file")
	case "upgrade", "self-update":
		flags.BoolVar(&a.update.list, "list", false, "list recent stable GitLab releases")
		flags.BoolVar(&a.update.list, "l", false, "list recent stable GitLab releases")
		flags.StringVar(&a.update.version, "version", "", "select a stable GitLab release")
		flags.StringVar(&a.update.version, "v", "", "select a stable GitLab release")
	case "export":
		flags.StringVar(&a.output, "out", "", "copy this binary for candidate comparison")
	case "enroll":
		flags.StringVar(&a.output, "out", "", "new private controller identity file")
		flags.StringVar(&a.enrollment.cluster, "cluster", "", "registered cluster ID")
		flags.StringVar(&a.enrollment.domain, "trust-domain", "", "fleet trust domain")
		flags.StringVar(&a.enrollment.hub, "hub", "", "admin HTTPS origin for token-based enrollment")
		flags.StringVar(&a.enrollment.tokenEnv, "token-env", "GANTRY_OPERATOR", "operator token variable")
	case "version", "render":
	default:
		return nil, fmt.Errorf("unknown command %q", a.mode)
	}
	if err := flags.Parse(a.args[1:]); err != nil {
		return nil, err
	}
	if flags.NArg() != 0 {
		return nil, errors.New("unexpected arguments")
	}
	if a.mode == "version" || a.mode == "render" {
		return a, nil
	}
	if a.mode == "upgrade" || a.mode == "self-update" {
		if err := a.update.validate(); err != nil {
			return nil, err
		}
		return a, nil
	}
	if a.mode == "enroll" {
		if err := a.enrollment.validate(a.output); err != nil {
			return nil, err
		}
		return a, nil
	}
	if a.mode == "export" {
		if !filepath.IsAbs(a.output) {
			return nil, errors.New("export requires an absolute -out path")
		}
		return a, nil
	}
	if file == "" {
		return nil, errors.New("a -config file is required")
	}
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if len(src) > 4<<20 {
		return nil, errors.New("configuration exceeds 4 MiB")
	}
	var header struct {
		Kind string `yaml:"kind"`
	}
	if err := yaml.Unmarshal(src, &header); err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(src))
	dec.KnownFields(true)
	switch header.Kind {
	case "Hub":
		if a.mode == "controller" {
			return nil, errors.New("expected a Controller configuration")
		}
		if err = dec.Decode(&a.hub); err == nil {
			// Fence older hubs that interpreted completed as a single FIFO
			// cursor. They must never dispatch jobs after a schema cutover.
			a.hub.hash = digest(append([]byte("service-queues-v1\n"), src...))
			if addr := os.Getenv("GANTRY_LISTEN"); addr != "" {
				a.hub.Listen = addr
			}
			if addr := os.Getenv("GANTRY_CONTROLLER_LISTEN"); addr != "" {
				a.hub.ControllerListen = addr
			}
			err = a.hub.validate(a.mode == "hub")
		}
	case "Controller":
		if a.mode == "hub" || a.mode == "migrate" || a.mode == "check-db" {
			return nil, errors.New("expected a Hub configuration")
		}
		if err = dec.Decode(&a.controller); err == nil {
			if addr := os.Getenv("GANTRY_LISTEN"); addr != "" {
				a.controller.Listen = addr
			}
			err = a.controller.validate(a.mode != "check")
		}
	default:
		return nil, errors.New("expected kind Hub or Controller")
	}
	if err != nil {
		return nil, err
	}
	if err = dec.Decode(new(yaml.Node)); err != io.EOF {
		return nil, errors.New("expected exactly one configuration document")
	}
	return a, nil
}

func (a *app) Run(ctx context.Context) error {
	switch a.mode {
	case "check":
		fmt.Println("Configuration valid")
	case "migrate", "check-db":
		url, err := readEnv(a.hub.DatabaseEnv, true, 1)
		if err != nil {
			return err
		}
		db, err := openDB(ctx, url)
		if err != nil {
			return err
		}
		defer closeResource(db)
		if a.mode == "check-db" {
			return checkDB(ctx, db)
		}
		return migrate(ctx, db)
	case "hub":
		return runHub(ctx, &a.hub)
	case "controller":
		return runController(ctx, &a.controller)
	case "enroll":
		return a.enrollment.run(ctx, a.output)
	case "render":
		return renderFromStdin(ctx)
	case "export":
		return exportBinary(a.output)
	case "upgrade", "self-update":
		return a.update.run(ctx, os.Stdout)
	case "version":
		fmt.Println(version)
	default:
		return errors.New("missing mode")
	}
	return nil
}

func exportBinary(output string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer closeResource(src)
	out, err := os.CreateTemp(filepath.Dir(output), ".gantry-*")
	if err != nil {
		return err
	}
	defer removeTemporaryFile(out.Name())
	_, err = io.Copy(out, src)
	if err == nil {
		err = out.Chmod(0555)
	}
	if e := out.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(out.Name(), output)
}
