package gantry

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gantry/internal/selector"
	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/util/validation"
)

type hubConfig struct {
	Updates          hubUpdateConfig `yaml:"updates"`
	caKey            []byte
	AutoMigrate      bool     `yaml:"autoMigrate"`
	WakePeers        []string `yaml:"wakePeers"`
	WakeSecretEnv    string   `yaml:"wakeSecretEnv"`
	wakeSecret       string
	Revision         int64                         `yaml:"revision"`
	APIVersion       string                        `yaml:"apiVersion"`
	Kind             string                        `yaml:"kind"`
	Listen           string                        `yaml:"listen"`
	ControllerListen string                        `yaml:"controllerListen"`
	ControllerTLS    controllerTLSConfig           `yaml:"controllerTLS"`
	PublicURL        string                        `yaml:"publicURL"`
	DatabaseEnv      string                        `yaml:"databaseEnv"`
	ProjectSuffixes  []string                      `yaml:"projectSuffixes"`
	Clusters         map[string]*clusterConfig     `yaml:"clusters"`
	Applications     map[string]*applicationConfig `yaml:"applications"`
	Users            map[string]*userConfig        `yaml:"users"`
	Roles            map[string]*roleConfig        `yaml:"roles"`
	SAML             *samlConfig                   `yaml:"saml"`
	OIDC             *oidcConfig                   `yaml:"oidc"`
	hash, database   string
	tokens           map[string]string
}

type oidcConfig struct {
	Issuer          string   `yaml:"issuer"`
	ClientID        string   `yaml:"clientID"`
	ClientSecretEnv string   `yaml:"clientSecretEnv"`
	GroupsClaim     string   `yaml:"groupsClaim"`
	Scopes          []string `yaml:"scopes"`
	secret          string
}

type clusterConfig struct {
	Group      string       `yaml:"group"`
	Production *bool        `yaml:"production"`
	Labels     configLabels `yaml:"labels"`
	TokenEnv   string       `yaml:"tokenEnv"`
}

type configLabels map[string]string

// Decoding YAML directly into map[string]string silently coerces numbers
// and booleans. Match the selector parser's string-only contract.
func (m *configLabels) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode || n.ShortTag() != "!!map" || n.Anchor != "" {
		return errors.New("cluster labels must be a mapping")
	}
	for _, node := range n.Content {
		if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" || node.Anchor != "" {
			return fmt.Errorf("expected string labels on line %d, quote numbers and booleans", node.Line)
		}
	}
	var raw map[string]string
	if err := n.Decode(&raw); err != nil {
		return err
	}
	*m = raw
	return nil
}

type applicationConfig struct {
	Rollout          *rolloutPolicy `yaml:"rollout"`
	Repository       string         `yaml:"repository"`
	Ref              string         `yaml:"ref"`
	Selector         yaml.Node      `yaml:"selector"`
	WebhookSecretEnv string         `yaml:"webhookSecretEnv"`
	query            selector.Selector
	secret           string
}

type userConfig struct {
	TokenEnv string   `yaml:"tokenEnv"`
	Teams    []string `yaml:"teams"`
}

type roleConfig struct {
	Users        []string `yaml:"users"`
	Teams        []string `yaml:"teams"`
	Actions      []string `yaml:"actions"`
	Groups       []string `yaml:"groups"`
	Clusters     []string `yaml:"clusters"`
	Applications []string `yaml:"applications"`
}

type controllerConfig struct {
	Prometheus      *prometheusConfig   `yaml:"prometheus"`
	KubernetesQPS   int                 `yaml:"kubernetesQPS"`
	KubernetesBurst int                 `yaml:"kubernetesBurst"`
	RenderWorkers   int                 `yaml:"renderWorkers"`
	APIVersion      string              `yaml:"apiVersion"`
	Kind            string              `yaml:"kind"`
	Cluster         string              `yaml:"cluster"`
	HubURL          string              `yaml:"hubURL"`
	ControllerTLS   controllerTLSConfig `yaml:"controllerTLS"`
	Listen          string              `yaml:"listen"`
	TokenEnv        string              `yaml:"tokenEnv"`
	Kubeconfig      string              `yaml:"kubeconfig"`
	Applications    map[string]*binding `yaml:"applications"`
	Upgrade         *upgradeConfig      `yaml:"upgrade"`
	token           string
}

type binding struct {
	ScaleTarget string   `yaml:"scaleTarget"`
	Repository  string   `yaml:"repository"`
	Ref         string   `yaml:"ref"`
	URL         string   `yaml:"url"`
	GitTokenEnv string   `yaml:"gitTokenEnv"`
	Chart       string   `yaml:"chart"`
	Namespace   string   `yaml:"namespace"`
	ValueFiles  []string `yaml:"valueFiles"`
	gitToken    string
}

type upgradeConfig struct {
	GitLab      bool                  `yaml:"gitlab"`
	PreviewOnly bool                  `yaml:"previewOnly"`
	Namespace   string                `yaml:"namespace"`
	Deployment  string                `yaml:"deployment"`
	Container   string                `yaml:"container"`
	Candidates  map[string]*candidate `yaml:"candidates"`
}

type candidate struct {
	GitLab bool   `yaml:"-" json:"gitlab,omitempty"`
	Image  string `yaml:"image" json:"image"`
	Binary string `yaml:"binary" json:"-"`
	SHA256 string `yaml:"sha256" json:"sha256"`
}

var (
	envKey         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	repoKey        = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)
	branch         = regexp.MustCompile(`^refs/heads/[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)
	sha            = regexp.MustCompile(`^[0-9a-f]{40}$`)
	checksum       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	imageRef       = regexp.MustCompile(`^[a-z0-9][a-z0-9.:/_-]*@sha256:[0-9a-f]{64}$`)
	releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?$`)
)

func nameOK(s string) bool     { return len(validation.IsDNS1123Label(s)) == 0 }
func revisionOK(s string) bool { return sha.MatchString(s) && s != strings.Repeat("0", 40) }
func repositoryOK(name, ref string) bool {
	if !repoKey.MatchString(name) || !branch.MatchString(ref) || strings.Contains(ref, "..") || strings.HasSuffix(ref, ".") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
func publicURL(s string, allowPath bool) bool {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(s, "#") || (!allowPath && u.Path != "") {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost")
}

func readEnv(key string, load bool, minLength int) (string, error) {
	if !envKey.MatchString(key) {
		return "", fmt.Errorf("invalid environment reference %q", key)
	}
	if !load {
		return "", nil
	}
	v := os.Getenv(key)
	if len(v) < minLength || strings.TrimSpace(v) != v || strings.ContainsAny(v, "\n\r") {
		return "", fmt.Errorf("set %s to a value of at least %d bytes without surrounding whitespace", key, minLength)
	}
	return v, nil
}

func (c *hubConfig) validate(load bool) error {
	if err := c.Updates.validate(len(c.WakePeers)); err != nil {
		return err
	}
	if c.Revision < 1 {
		return errors.New("hub revision must be a positive integer")
	}
	if c.APIVersion != apiVersion || !publicURL(c.PublicURL, false) {
		return fmt.Errorf("expected %s and an HTTPS publicURL without a path (HTTP only on loopback)", apiVersion)
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return err
	}
	if c.ControllerListen == "" {
		c.ControllerListen = "127.0.0.1:8443"
	}
	if _, port, err := net.SplitHostPort(c.ControllerListen); err != nil || port == "" || c.ControllerListen == c.Listen && port != "0" {
		return errors.New("controllerListen must be a separate host:port for mutual TLS")
	}
	if err := c.ControllerTLS.validate(true); err != nil {
		return err
	}
	db, err := readEnv(c.DatabaseEnv, load, 1)
	if err != nil {
		return err
	}
	c.database = db
	if len(c.Clusters) == 0 || len(c.Applications) == 0 || len(c.Roles) == 0 || len(c.Users) == 0 && c.OIDC == nil && c.SAML == nil {
		return errors.New("define clusters, applications, roles and a login method")
	}
	for _, suffix := range c.ProjectSuffixes {
		if suffix == "" {
			return errors.New("empty project suffix")
		}
	}
	c.tokens = map[string]string{}
	seen := map[string]bool{c.DatabaseEnv: true}
	if load {
		seen[digest([]byte(c.database))] = true
	}
	credential := func(key, subject string) (string, error) {
		value, err := readEnv(key, load, 32)
		if err != nil {
			return "", err
		}
		hash := digest([]byte(value))
		if seen[key] || load && seen[hash] {
			return "", fmt.Errorf("reused credential in %s", key)
		}
		seen[key] = true
		if load {
			seen[hash] = true
			if subject != "" {
				c.tokens[hash] = subject
			}
		}
		return value, nil
	}
	if c.ControllerTLS.managed() {
		raw, err := credential(c.ControllerTLS.KeyEnv, "")
		if err != nil {
			return err
		}
		if load {
			c.caKey, err = hex.DecodeString(raw)
			if err != nil || len(c.caKey) != 32 {
				return errors.New("controllerTLS.keyEnv must supply 32 random bytes encoded as 64 hexadecimal digits")
			}
		}
	}
	if len(c.WakePeers) > 0 {
		c.wakeSecret, err = credential(c.WakeSecretEnv, "")
		if err != nil {
			return err
		}
		for _, s := range c.WakePeers {
			u, e := url.Parse(s)
			if e != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				return errors.New("wakePeers must be HTTP(S) origins")
			}
		}
	}
	for id, v := range c.Clusters {
		if !nameOK(id) || v == nil || !nameOK(v.Group) || v.Production == nil {
			return fmt.Errorf("cluster %q needs a valid ID, group and explicit production flag", id)
		}
		if _, err := selector.Labels(id, v.Labels, c.ProjectSuffixes); err != nil {
			return err
		}
		if _, err := credential(v.TokenEnv, "cluster:"+id); err != nil {
			return err
		}
	}
	for name, v := range c.Users {
		if !nameOK(name) || v == nil {
			return fmt.Errorf("invalid user %q", name)
		}
		if _, err := credential(v.TokenEnv, "user:"+name); err != nil {
			return err
		}
	}
	for name, v := range c.Applications {
		if !nameOK(name) || len(name) > 53 || v == nil || !repositoryOK(v.Repository, v.Ref) {
			return fmt.Errorf("invalid application, repository or branch for %q", name)
		}
		if err := v.Rollout.validate(); err != nil {
			return fmt.Errorf("application %s rollout: %w", name, err)
		}
		data, err := yaml.Marshal(map[string]any{"selector": &v.Selector})
		if err != nil {
			return err
		}
		v.query, err = selector.New().WithYAML(data).Build()
		if err != nil {
			return fmt.Errorf("application %s: %w", name, err)
		}
		if v.WebhookSecretEnv != "" {
			v.secret, err = credential(v.WebhookSecretEnv, "")
			if err != nil {
				return err
			}
		}
	}
	if err := c.validateRoles(); err != nil {
		return err
	}
	if s := c.SAML; s != nil {
		if !envKey.MatchString(s.MetadataEnv) || !envKey.MatchString(s.CertificateEnv) || !envKey.MatchString(s.PrivateKeyEnv) || s.GroupsAttribute == "" {
			return errors.New("SAML requires idpMetadataEnv, certificateEnv, privateKeyEnv and groupsAttribute")
		}
		for _, name := range []string{s.MetadataEnv, s.CertificateEnv, s.PrivateKeyEnv} {
			if seen[name] {
				return fmt.Errorf("reused credential in %s", name)
			}
			seen[name] = true
		}
	}
	if o := c.OIDC; o != nil {
		if o.ClientID == "" || !publicURL(o.Issuer, true) {
			return errors.New("provide issuer and clientID for OIDC")
		}
		if o.GroupsClaim == "" {
			o.GroupsClaim = "groups"
		}
		o.secret, err = readEnv(o.ClientSecretEnv, load, 1)
		if err != nil {
			return err
		}
		if seen[o.ClientSecretEnv] || load && seen[digest([]byte(o.secret))] {
			return errors.New("use a dedicated OIDC secret")
		}
	}
	return nil
}

func (c *hubConfig) validateRoles() error {
	for name, r := range c.Roles {
		if !nameOK(name) || r == nil || len(r.Users)+len(r.Teams) == 0 || len(r.Actions) == 0 || len(r.Groups)+len(r.Clusters) == 0 {
			return fmt.Errorf("role %q needs principals, actions and explicit cluster or group scope", name)
		}
		for _, u := range r.Users {
			switch {
			case strings.HasPrefix(u, "user:") && c.Users[strings.TrimPrefix(u, "user:")] != nil:
			case strings.HasPrefix(u, "hook:") && c.Applications[strings.TrimPrefix(u, "hook:")] != nil:
			case strings.HasPrefix(u, "oidc:") && len(u) > 5 && c.OIDC != nil:
			case strings.HasPrefix(u, "saml:") && len(u) > 5 && c.SAML != nil:
			default:
				return fmt.Errorf("unknown principal %q in role %s", u, name)
			}
		}
		for _, team := range r.Teams {
			if team == "" {
				return fmt.Errorf("empty team in role %q", name)
			}
		}
		for _, action := range r.Actions {
			if !slices.Contains([]string{"view", "deploy", "labels", "preview", "upgrade", "enroll", "upgradeHub"}, action) {
				return fmt.Errorf("unknown action %q in role %s", action, name)
			}
			if action == "upgradeHub" && (!slices.Equal(r.Clusters, []string{"*"}) || len(r.Groups) > 0 || !slices.Equal(r.Applications, []string{"*"}) || slices.ContainsFunc(r.Users, func(u string) bool { return strings.HasPrefix(u, "hook:") })) {
				return fmt.Errorf("role %s needs explicit global cluster and application scope without hooks to upgrade the hub", name)
			}
			if action == "enroll" && len(r.Applications) > 0 && !slices.Contains(r.Applications, "*") {
				return fmt.Errorf("role %s cannot restrict cluster enrollment to individual applications", name)
			}
			if (action == "deploy" || action == "view") && len(r.Applications) == 0 {
				return fmt.Errorf("role %s needs application scope", name)
			}
		}
		for _, v := range r.Applications {
			if v != "*" && c.Applications[v] == nil {
				return fmt.Errorf("unknown application %q", v)
			}
		}
		for _, v := range r.Clusters {
			if v != "*" && c.Clusters[v] == nil {
				return fmt.Errorf("unknown cluster %q", v)
			}
		}
		for _, v := range r.Groups {
			found := false
			for _, cluster := range c.Clusters {
				if cluster.Group == v {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("unknown cluster group %q", v)
			}
		}
	}
	return nil
}

func (c *controllerConfig) validate(load bool) error {
	if c.KubernetesQPS == 0 {
		c.KubernetesQPS = 50
	}
	if c.KubernetesBurst == 0 {
		c.KubernetesBurst = 100
	}
	if c.RenderWorkers == 0 {
		c.RenderWorkers = 2
	}
	if c.KubernetesQPS < 1 || c.KubernetesQPS > 10000 || c.KubernetesBurst < 1 || c.KubernetesBurst > 10000 || c.RenderWorkers < 1 || c.RenderWorkers > 64 {
		return errors.New("kubernetesQPS and kubernetesBurst must be 1 to 10000, renderWorkers must be 1 to 64")
	}
	if c.APIVersion != apiVersion || !nameOK(c.Cluster) || !strings.HasPrefix(c.HubURL, "https://") || !publicURL(c.HubURL, false) || len(c.Applications) == 0 {
		return fmt.Errorf("expected %s, a cluster ID, applications and an HTTPS hubURL without a path", apiVersion)
	}
	if err := c.ControllerTLS.validate(false); err != nil {
		return err
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8081"
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return err
	}
	token, err := readEnv(c.TokenEnv, load, 32)
	if err != nil {
		return err
	}
	c.token = token
	targets := map[string]bool{}
	for name, v := range c.Applications {
		if !nameOK(name) || len(name) > 53 || v == nil || !repositoryOK(v.Repository, v.Ref) || !nameOK(v.Namespace) || !fs.ValidPath(v.Chart) {
			return fmt.Errorf("invalid application binding %q", name)
		}
		if v.ScaleTarget != "" {
			key := v.Namespace + "/" + v.ScaleTarget
			if c.Prometheus == nil || !nameOK(v.ScaleTarget) || !nameOK(v.ScaleTarget+"-green") || targets[key] {
				return fmt.Errorf("application %s requires a unique rollout scale target in its namespace and prometheus", name)
			}
			targets[key] = true
		}
		if !filepath.IsAbs(v.URL) && (!publicURL(v.URL, true) || !strings.HasPrefix(v.URL, "https:")) {
			return fmt.Errorf("application %s needs an HTTPS Git URL or an absolute repository path", name)
		}
		if v.GitTokenEnv != "" {
			if filepath.IsAbs(v.URL) || v.GitTokenEnv == c.TokenEnv {
				return errors.New("use HTTPS and a separate token for Git credentials")
			}
			v.gitToken, err = readEnv(v.GitTokenEnv, load, 1)
			if err != nil {
				return err
			}
			if load && v.gitToken == c.token {
				return errors.New("use a dedicated Git token")
			}
		}
		for _, path := range v.ValueFiles {
			// Apply the rules of resolvePaths now. A stray brace or a
			// backslash would otherwise fail every job for this binding.
			probe := labelSlot.ReplaceAllString(path, "x")
			if !fs.ValidPath(probe) || probe == "." || strings.ContainsAny(probe, "{}\\") {
				return fmt.Errorf("invalid values path for %q, use slash-separated segments and complete {label} references", name)
			}
		}
	}
	if err := c.Prometheus.setup(c, load); err != nil {
		return err
	}
	if u := c.Upgrade; u != nil {
		if !nameOK(u.Namespace) || !nameOK(u.Deployment) || !nameOK(u.Container) || len(u.Candidates) == 0 && !u.GitLab || len(u.Candidates) > 32 || u.GitLab && len(u.Candidates) > 0 {
			return errors.New("upgrade requires namespace, deployment, container and either gitlab or pinned candidates")
		}
		if load && u.GitLab && !controllerPlatform(binaryName()) {
			return errors.New("GitLab controller upgrades require Linux amd64 or arm64")
		}
		for v, release := range u.Candidates {
			if len(v) > 128 || !releaseVersion.MatchString(v) || release == nil || len(release.Image) > 512 || !imageRef.MatchString(release.Image) || !checksum.MatchString(release.SHA256) || !filepath.IsAbs(release.Binary) {
				return fmt.Errorf("candidate %q needs a release version, digest-pinned image, absolute binary path and SHA-256", v)
			}
		}
		for _, b := range c.Applications {
			if b.Namespace == u.Namespace {
				return errors.New("application and controller namespaces must be different")
			}
		}
	}
	return nil
}
