package sty

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/get"
	"pig/cli/license"
	"pig/internal/config"
	"pig/internal/output"
	"strings"

	"github.com/sirupsen/logrus"
)

type InitOptions struct {
	TargetPath  string
	Force       bool
	Mirror      bool
	AcceptEULA  bool
	Version     string
	DownloadDir string
	Args        []string
}

func Init(opts InitOptions) error {
	version, err := resolveReleaseVersionInput(opts.Version, opts.Args, output.CodeStyInitInvalidArgs)
	if err != nil {
		return err
	}
	if _, _, _, err := inspectInstallTarget(opts.TargetPath, opts.Force); err != nil {
		return err
	}
	eulaAccepted := opts.AcceptEULA
	if license.Manager.Valid {
		if err := acceptProEULA(eulaAccepted); err != nil {
			return err
		}
		eulaAccepted = true
	}

	network := get.ProbeNetwork(get.ProbeOptions{ChinaMirror: opts.Mirror})
	srcTarball, version, err := downloadPigstySource(network, version, opts.DownloadDir, nil)
	if err != nil {
		return err
	}
	if err := installPigsty(srcTarball, opts.TargetPath, installOptions{
		Overwrite: opts.Force, AcceptEULA: eulaAccepted,
	}); err != nil {
		logrus.Errorf("failed to install pigsty src %s: %v", version, err)
		return commandFailed(output.CodeStyInitFailed, err)
	}
	return nil
}

func downloadPigstySource(network get.Network, version, dir string, report func(int64, int64)) ([]byte, string, error) {
	var ver *get.VersionInfo
	if network.Versions == nil {
		if report == nil {
			logrus.Warnf("Fail to get pigsty version list, use the built-in version %s", config.PigstyVersion)
		}
		if version == "latest" {
			version = config.PigstyVersion
		}
		ver = network.LookupVersion(version)
	} else {
		version = network.CompleteVersion(version)
		ver = network.LookupVersion(version)
	}
	if ver == nil {
		if report == nil {
			logrus.Errorf("invalid pigsty version: %v", version)
		}
		return nil, version, commandFailedf(output.CodeStyInitInvalidArgs, "invalid pigsty version: %s", version)
	}
	version = ver.Version

	if report == nil {
		logrus.Infof("Get pigsty src %s from %s to %s", ver.Version, ver.DownloadURL, dir)
	}
	if err := ver.DownloadToWithProgress(dir, report); err != nil {
		if report == nil {
			logrus.Errorf("failed to download pigsty src %s: %v", version, err)
		}
		return nil, version, commandFailed(output.CodeStyInitFailed, fmt.Errorf("failed to download pigsty src %s: %w", version, err))
	}

	srcPath := filepath.Join(dir, fmt.Sprintf("pigsty-%s.tgz", version))
	srcTarball, err := os.ReadFile(srcPath)
	if err != nil {
		if report == nil {
			logrus.Errorf("failed to load pigsty src %s: %v", version, err)
		}
		return nil, version, commandFailed(output.CodeStyInitFailed, fmt.Errorf("failed to load pigsty src %s: %w", version, err))
	}
	return srcTarball, version, nil
}

// ReleaseReport describes the selected upstream metadata. Path is set only
// after a successful download or verification of a cached archive.
type ReleaseReport struct {
	Source   string            `json:"source" yaml:"source"`
	Releases []get.VersionInfo `json:"releases" yaml:"releases"`
	Path     string            `json:"path,omitempty" yaml:"path,omitempty"`
}

type DownloadOptions struct {
	Report      *ReleaseReport
	Version     string
	DownloadDir string
	Mirror      bool
	Args        []string
}

func Download(opts DownloadOptions) error {
	version, err := resolveReleaseVersionInput(opts.Version, opts.Args, output.CodeStyReleaseInvalidArgs)
	if err != nil {
		return err
	}

	logrus.Info("fetching pigsty version info...")
	network := get.ProbeNetwork(get.ProbeOptions{ChinaMirror: opts.Mirror})
	if network.Versions == nil {
		logrus.Errorf("Fail to get pigsty version list")
		return commandFailedf(output.CodeStyReleaseMetadataUnavailable, "failed to get pigsty version list")
	}

	if completeVer := network.CompleteVersion(version); completeVer != version {
		logrus.Debugf("Complete pigsty version from %s to %s", version, completeVer)
		version = completeVer
	}

	ver := network.LookupVersion(version)
	if ver == nil {
		logrus.Errorf("Invalid version: %s", version)
		return commandFailedf(output.CodeStyReleaseInvalidArgs, "invalid version: %s", version)
	}
	version = ver.Version
	logrus.Infof("Get pigsty src %s from %s to %s", ver.Version, ver.DownloadURL, opts.DownloadDir)

	logrus.Debugf("Download pigsty src %s to %s", version, opts.DownloadDir)
	if err := ver.DownloadTo(opts.DownloadDir); err != nil {
		logrus.Errorf("failed to download pigsty src: %v", err)
		return commandFailed(output.CodeStyReleaseDownloadFailed, err)
	}
	if opts.Report != nil {
		*opts.Report = ReleaseReport{Source: network.ListSource, Releases: []get.VersionInfo{*ver}, Path: filepath.Join(opts.DownloadDir, "pigsty-"+version+".tgz")}
	}
	return nil
}

func resolveReleaseVersionInput(flagValue string, args []string, code int) (string, error) {
	version := strings.TrimSpace(flagValue)
	if len(args) > 1 || (len(args) == 1 && version != "") {
		return "", commandFailedf(code, "specify the Pigsty version either positionally or with --version, not both")
	}
	if len(args) == 1 {
		version = strings.TrimSpace(args[0])
	}
	if version == "" {
		version = "latest"
	}
	return version, nil
}

type ListOptions struct {
	Report *ReleaseReport
	Mirror bool
	Args   []string
}

func ListVersionsWithOptions(opts ListOptions) error {
	logrus.Info("fetching pigsty version info...")
	network := get.ProbeNetwork(get.ProbeOptions{ChinaMirror: opts.Mirror})
	if network.Versions == nil {
		logrus.Errorf("Fail to list pigsty versions")
		return commandFailedf(output.CodeStyReleaseMetadataUnavailable, "failed to list pigsty versions")
	}

	var since string
	args := opts.Args
	if len(args) > 0 {
		if len(args) > 1 {
			logrus.Warnf("expect at most one version string, unexpected args: %s", strings.Join(args, " "))
		}
		if args[0] == "all" {
			since = "v1.0.0"
			logrus.Debugf("list all versions, set since to %s", since)
		} else {
			since = network.CompleteVersion(args[0])
			logrus.Debugf("complete given %s to %s", args[0], since)
		}
	} else {
		since = "v3.0.0"
		logrus.Debugf("no version given, fallback to %s", since)
	}

	if !get.ValidVersion(since) {
		logrus.Errorf("invalid version: %s", since)
		return commandFailedf(output.CodeStyReleaseInvalidArgs, "invalid version: %s", since)
	}
	logrus.Debugf("the since version %s given", since)

	logrus.Infof("pigsty versions since %s ,from %s", since, network.ListSource)
	if opts.Report != nil {
		*opts.Report = ReleaseReport{Source: network.ListSource, Releases: network.VersionsSince(since)}
	}
	network.PrintVersions(since)
	return nil
}

type DeployOptions struct {
	ExplicitHome, ExplicitInventory bool
	Playbook                        string
	PigstyHome                      string
	PigstyConfig                    string
	Progress                        string
	Structured                      bool
	Verbosity                       int
	NoLog, NoStatus                 bool
	Report                          *DeployReport
	inventoryRevision               string
}

func Deploy(opts DeployOptions) error {
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		if !opts.Structured {
			logrus.Errorf("ansible-playbook command not found: %v", err)
			logrus.Infof("have you run: pig sty boot to install ansible?")
		}
		return commandFailed(output.CodeStyDeployDependencyMissing, err)
	}

	playbookName, err := opts.inputs()
	if err != nil {
		return err
	}
	if !opts.Structured && opts.Verbosity >= deployOverview {
		logrus.Warnf("Starting %s immediately. This changes target hosts. Press Ctrl+C to interrupt.", playbookName)
	}
	return commandFailed(output.CodeStyDeployFailed, runDeployment(opts, playbookName))
}
