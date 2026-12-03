package helper

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"tim/internal/spec"
)

// Config comes from the helper's own environment. Nothing in it can be set by
// the web server.
type Config struct {
	DockerSock string
	Listen     string            // unix socket shared with the controller
	State      string            // host folder for silo settings, mounted at the same path
	Storage    map[string]string // name -> host folder
	Controller string            // controller container name
	CoreNet    string            // internal network: controller, Prowlarr, arrs, cross-seed
	SelfImage  string            // image of this program
	Images     map[string]string
	UID, GID   int
	EchoHost   string
	HomeSilo   string // the one silo whose website may use the home address
	// TestMode lets tests use plain http and private DNS answers.
	TestMode bool
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func LoadConfig() (Config, error) {
	c := Config{
		DockerSock: env("TIM_DOCKER_SOCK", "/var/run/docker.sock"),
		Listen:     env("TIM_HELPER_SOCK", "/run/tim/helper.sock"),
		State:      env("TIM_STATE", ""),
		Controller: env("TIM_CONTROLLER", "tim-controller"),
		CoreNet:    env("TIM_CORE_NET", "tim-core"),
		SelfImage:  env("TIM_IMAGE", "tim:latest"),
		EchoHost:   strings.ToLower(env("TIM_ECHO_HOST", "api.ipify.org")),
		HomeSilo:   env("TIM_HOME_SILO", ""),
		TestMode:   env("TIM_TEST_MODE", "") == "i-understand-this-is-unsafe",
		Images: map[string]string{
			"gluetun":   env("TIM_IMAGE_GLUETUN", "qmcgaw/gluetun:v3.41.3"),
			"qbit":      env("TIM_IMAGE_QBIT", "linuxserver/qbittorrent:5.2.4"),
			"browser":   env("TIM_IMAGE_BROWSER", "jlesage/firefox:v26.11.3"),
			"crossseed": env("TIM_IMAGE_CROSSSEED", "ghcr.io/cross-seed/cross-seed:6.13.9"),
		},
		Storage: map[string]string{},
	}
	var err error
	if c.UID, err = strconv.Atoi(env("TIM_UID", "911")); err != nil {
		return c, err
	}
	if c.GID, err = strconv.Atoi(env("TIM_GID", "911")); err != nil {
		return c, err
	}
	if c.UID == 0 || c.GID == 0 {
		return c, fmt.Errorf("TIM_UID and TIM_GID must not be 0")
	}
	// Not a full address: the rest is added to it.
	if !spec.ValidDomain(c.EchoHost) {
		return c, fmt.Errorf("TIM_ECHO_HOST must be a plain name like api.ipify.org")
	}
	if !filepath.IsAbs(c.State) || len(c.State) < 4 {
		return c, fmt.Errorf("TIM_STATE must be a full host path")
	}
	for _, kv := range strings.Split(env("TIM_STORAGE", ""), ",") {
		if kv == "" {
			continue
		}
		n, p, ok := strings.Cut(kv, "=")
		if !ok || !spec.ValidSlug(n) || !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" || strings.Contains(p, ":") {
			return c, fmt.Errorf("TIM_STORAGE: %q must look like name=/full/path", kv)
		}
		c.Storage[n] = p
	}
	if len(c.Storage) == 0 {
		return c, fmt.Errorf("TIM_STORAGE is empty")
	}
	return c, nil
}

// SiloDir is where a silo's torrents live on one storage root.
func SiloDir(root, slug string) string { return filepath.Join(root, "silos", slug, "torrents") }
