package core

/*	License: GPLv3
	Authors:
		Mirko Brombin <mirko@fabricators.ltd>
		Vanilla OS Contributors <https://github.com/vanilla-os/>
	Copyright: 2024
	Description:
		ABRoot is utility which provides full immutability and
		atomicity to a Linux system, by transacting between
		two root filesystems. Updates are performed using OCI
		images, to ensure that the system is always in a
		consistent state.
*/

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vanilla-os/abroot/settings"
)

// Grub represents a grub instance, it exposes methods to generate a new grub
// config compatible with ABRoot, and to check if the system is booted into
// the present root or the future root
type Grub struct {
	PresentRoot string
	FutureRoot  string
}

const abrootMarker = "REPLACED_BY_ABROOT"

// generateABGrubConf generates a new grub config with the given details
func generateABGrubConf(kernelVersion string, rootPath string, rootUuid string, rootLabel string, generatedGrubConfigPath string) error {
	PrintVerboseInfo("generateABGrubConf", "generating grub config for ABRoot")

	kargs, err := KargsRead()
	if err != nil {
		PrintVerboseErr("generateABGrubConf", 0, err)
		return err
	}

	var grubPath, bootPrefix, systemRoot string
	if settings.Cnf.ThinProvisioning {
		grubPath = filepath.Join(rootPath, "boot", "init", rootLabel)
		bootPrefix = "/" + rootLabel

		diskM := NewDiskManager()
		sysRootPart, err := diskM.GetPartitionByLabel(rootLabel)
		if err != nil {
			PrintVerboseErr("generateABGrubConf", 3, err)
			return err
		}
		systemRoot = "/dev/mapper/" + sysRootPart.Device
	} else {
		grubPath = filepath.Join(rootPath, "boot", "grub")
		bootPrefix = "/.system/boot"
		systemRoot = "UUID=" + rootUuid
	}

	confPath := filepath.Join(grubPath, "abroot.cfg")
	template := `  search --no-floppy --fs-uuid --set=root %s
  linux   %s/vmlinuz-%s root=%s %s
  initrd  %s/initrd.img-%s
`

	err = os.MkdirAll(grubPath, 0755)
	if err != nil {
		PrintVerboseErr("generateABGrubConf", 2, err)
		return err
	}

	abrootBootConfig := fmt.Sprintf(template, rootUuid, bootPrefix, kernelVersion, systemRoot, kargs, bootPrefix, kernelVersion)

	generatedGrubConfigContents, err := os.ReadFile(filepath.Join(rootPath, generatedGrubConfigPath))
	if err != nil {
		PrintVerboseErr("generateABGrubConf", 3, "could not read grub config", err)
		return err
	}

	generatedGrubConfig := string(generatedGrubConfigContents)

	if !strings.Contains(generatedGrubConfig, abrootMarker) {
		err := errors.New("could not find replacement string \"" + abrootMarker + "\", check /etc/grub.d configuration")
		PrintVerboseErr("generateABGrubConf", 3.1, err)
		return err
	}
	grubConfigWithBootEntry := strings.Replace(generatedGrubConfig, "REPLACED_BY_ABROOT", abrootBootConfig, 1)

	err = os.WriteFile(confPath, []byte(grubConfigWithBootEntry), 0644)
	if err != nil {
		PrintVerboseErr("generateABGrubConf", 4, "could not read grub config", err)
		return err
	}

	PrintVerboseInfo("generateABGrubConf", "done")
	return nil
}

func isBlockBoundary(line string, beginPrefix string, endPrefix string) (isBoundary, isBegin bool) {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, beginPrefix) {
		return true, true
	}
	if strings.HasPrefix(t, endPrefix) {
		return true, false
	}
	return false, false
}

// filterGrubCfg filters out configurations that includes a marker to
// avoid adding unnecessary menuentrires

func filterGrubCfg(input string, marker string, beginPrefix string, endPrefix string) string {
	trailingNewline := strings.HasSuffix(input, "\n")
	body := input
	if trailingNewline {
		body = input[:len(input)-1]
	}
	lines := strings.Split(body, "\n")
	if input == "" {
		return ""
	}

	out := make([]string, 0, len(lines))
	inBlock := false
	blockStart := 0
	blockBad := false

	for _, line := range lines {
		ok, isBegin := isBlockBoundary(line, beginPrefix, endPrefix)
		if !inBlock {
			out = append(out, line)
			if ok && isBegin {
				inBlock = true
				blockStart = len(out) - 1
				blockBad = false
			}
			continue
		}
		if !ok {
			if strings.Contains(line, marker) {
				blockBad = true
			}
			out = append(out, line)
			continue
		}
		if isBegin {
			if strings.Contains(line, marker) {
				blockBad = true
			}
			out = append(out, line)
			continue
		}
		out = append(out, line)
		if strings.Contains(line, marker) {
			blockBad = true
		}
		if blockBad {
			out = out[:blockStart]
		}
		inBlock = false
		blockBad = false
	}

	result := strings.Join(out, "\n")
	if trailingNewline && !strings.HasSuffix(result, "\n") {
		result += "\n"
	}
	return result
}

func reverseFilterGrubCfg(input string, marker string, beginPrefix string, endPrefix string) string {
	if input == "" {
		return ""
	}

	trailingNewline := strings.HasSuffix(input, "\n")
	lines := strings.Split(strings.TrimSuffix(input, "\n"), "\n")
	out := make([]string, 0, len(lines))
	inBlock := false
	blockStart := 0

	for _, line := range lines {
		ok, isBegin := isBlockBoundary(line, beginPrefix, endPrefix)
		if !inBlock {
			if ok && isBegin {
				blockStart = len(out)
				inBlock = true
				out = append(out, line)
			} else if strings.Contains(line, marker) {
				out = append(out, line)
			}
			continue
		}
		out = append(out, line)
		if ok && !isBegin {
			block := strings.Join(out[blockStart:], "\n")
			if !strings.Contains(block, marker) {
				out = out[:blockStart]
			}
			inBlock = false
		}
	}

	if inBlock && !strings.Contains(strings.Join(out[blockStart:], "\n"), marker) {
		out = out[:blockStart]
	}

	result := strings.Join(out, "\n")
	if trailingNewline && result != "" {
		result += "\n"
	}
	return result
}


// NewGrub creates a new Grub instance
func NewGrub(bootPart Partition) (*Grub, error) {
	PrintVerboseInfo("NewGrub", "running...")

	grubPath := filepath.Join(bootPart.MountPoint, "grub")
	confPath := filepath.Join(grubPath, "grub.cfg")

	cfg, err := os.ReadFile(confPath)
	if err != nil {
		PrintVerboseErr("NewGrub", 0, err)
		return nil, err
	}

	var presentRoot, futureRoot string

	for _, entry := range strings.Split(string(cfg), "\n") {
		if strings.Contains(entry, "abroot-a") {
			if strings.Contains(entry, "Current State") {
				presentRoot = "a"
			} else if strings.Contains(entry, "Previous State") {
				futureRoot = "a"
			}
		} else if strings.Contains(entry, "abroot-b") {
			if strings.Contains(entry, "Current State") {
				presentRoot = "b"
			} else if strings.Contains(entry, "Previous State") {
				futureRoot = "b"
			}
		}
	}

	if presentRoot == "" || futureRoot == "" {
		err := errors.New("could not find root partitions")
		PrintVerboseErr("NewGrub", 1, err)
		return nil, err
	}

	PrintVerboseInfo("NewGrub", "done")
	return &Grub{
		PresentRoot: presentRoot,
		FutureRoot:  futureRoot,
	}, nil
}

func (g *Grub) IsBootedIntoPresentRoot() (bool, error) {
	PrintVerboseInfo("Grub.IsBootedIntoPresentRoot", "running...")

	a := NewABRootManager()
	future, err := a.GetFuture()
	if err != nil {
		return false, err
	}

	if g.FutureRoot == "a" {
		PrintVerboseInfo("Grub.IsBootedIntoPresentRoot", "done")
		return future.Label == settings.Cnf.PartLabelA, nil
	} else {
		PrintVerboseInfo("Grub.IsBootedIntoPresentRoot", "done")
		return future.Label == settings.Cnf.PartLabelB, nil
	}
}
