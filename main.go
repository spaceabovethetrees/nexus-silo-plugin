package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"os"
	"os/signal"
	goruntime "runtime"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/hashicorp/go-hclog"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
	sdkruntime "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
)

//go:embed manifest.json
var manifestJSON []byte

//go:embed ui
var embeddedUI embed.FS

//go:embed CHANGELOG.md
var embeddedChangelog string

const (
	pluginID         = "community.nexus"
	pluginVersion    = "1.6.0-beta.1"
	mdblistBase      = "https://api.mdblist.com"
	logRetention     = 14 * 24 * time.Hour
	logRetentionDays = 14
	maxLogFileBytes  = 2 * 1024 * 1024
	maxDailyLogBytes = 25 * 1024 * 1024
	logRingCapacity  = 10000
	eventDebounce    = 15 * time.Second
)

func isPrereleaseVersion(ver string) bool {
	lower := strings.ToLower(strings.TrimSpace(ver))
	return strings.Contains(lower, "-beta") || strings.Contains(lower, "-dev")
}

func loadManifest() (*pluginv1.PluginManifest, error) {
	manifest, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		return nil, fmt.Errorf("load embedded manifest: %w", err)
	}

	executablePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable path: %w", err)
	}
	binaryData, err := os.ReadFile(executablePath)
	if err != nil {
		return nil, fmt.Errorf("read executable %q: %w", executablePath, err)
	}
	checksum := sha256.Sum256(binaryData)
	manifest.Checksum = hex.EncodeToString(checksum[:])
	if len(manifest.GetSupportedPlatforms()) == 0 {
		manifest.SupportedPlatforms = []*pluginv1.SupportedPlatform{
			{Os: goruntime.GOOS, Arch: goruntime.GOARCH},
		}
	}
	return manifest, nil
}

func main() {
	logger := hclog.New(&hclog.LoggerOptions{Name: pluginID})

	manifest, err := loadManifest()
	if err != nil {
		fmt.Fprintf(os.Stderr, "load manifest: %v\n", err)
		os.Exit(1)
	}

	app := NewApp(logger)
	defer app.Shutdown()
	mux := app.buildHTTPMux()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		app.Shutdown()
		os.Exit(0)
	}()

	sdkruntime.Serve(sdkruntime.ServeConfig{
		Logger: logger,
		Servers: sdkruntime.CapabilityServers{
			Runtime:       &runtimeServer{manifest: manifest, app: app},
			EventConsumer: &eventConsumerServer{app: app},
			HttpRoutes:    &httpRoutesServer{mux: mux},
		},
	})
}
