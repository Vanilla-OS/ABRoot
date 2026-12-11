package cmd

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
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"

	digest "github.com/opencontainers/go-digest"
	"github.com/spf13/cobra"

	"github.com/vanilla-os/abroot/core"
	"github.com/vanilla-os/abroot/settings"
	"github.com/vanilla-os/differ/diff"
	"github.com/vanilla-os/orchid/cmdr"
)

func NewUpgradeCommand() *cmdr.Command {
	cmd := cmdr.NewCommand(
		"upgrade",
		abroot.Trans("upgrade.long"),
		abroot.Trans("upgrade.short"),
		func(cmd *cobra.Command, args []string) error {
			err := upgrade(cmd, args)
			if err != nil {
				os.Exit(1)
			}
			return nil
		},
	)

	cmd.WithBoolFlag(
		cmdr.NewBoolFlag(
			"check-only",
			"c",
			abroot.Trans("upgrade.checkOnlyFlag"),
			false))

	cmd.WithBoolFlag(
		cmdr.NewBoolFlag(
			"json",
			"j",
			abroot.Trans("upgrade.jsonOutputFlag"),
			false))

	cmd.WithBoolFlag(
		cmdr.NewBoolFlag(
			"dry-run",
			"d",
			abroot.Trans("upgrade.dryRunFlag"),
			false))

	cmd.WithBoolFlag(
		cmdr.NewBoolFlag(
			"force",
			"f",
			abroot.Trans("upgrade.forceFlag"),
			false))

	cmd.WithBoolFlag(
		cmdr.NewBoolFlag(
			"delete-old-system",
			"",
			abroot.Trans("upgrade.deleteOld"),
			false))

	cmd.WithBoolFlag(
		cmdr.NewBoolFlag(
			"cancel",
			"",
			abroot.Trans("upgrade.cancel"),
			false))

	cmd.WithBoolFlag(
		cmdr.NewBoolFlag(
			"unblock",
			"",
			abroot.Trans("upgrade.unblock"),
			false))

	cmd.Example = "abroot upgrade"

	return cmd
}

func upgrade(cmd *cobra.Command, args []string) error {
	checkOnly, err := cmd.Flags().GetBool("check-only")
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	jsonOutput, err := cmd.Flags().GetBool("json")
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	dryRun, err := cmd.Flags().GetBool("dry-run")
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	deleteOldSystem, err := cmd.Flags().GetBool("delete-old-system")
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	block, err := cmd.Flags().GetBool("cancel")
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	unblock, err := cmd.Flags().GetBool("unblock")
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	if block {
		if dryRun {
			cmdr.Info.Println("skipped blocking due to dry run")
			return nil
		}

		err := core.MakeStopRequest()
		if err != nil {
			cmdr.Error.Println(err)
		}
		return err
	}

	if unblock {
		if dryRun {
			cmdr.Info.Println("can't use unblock and dryrun together")
			return nil
		}

		err = core.CancelStopRequest()
		if err != nil {
			cmdr.Warning.Println("could not unblock operations:", err)
		}
	}

	aBsys, err := core.NewABSystem()
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	if !checkOnly && jsonOutput {
		cmdr.Error.Println(abroot.Trans("upgrade.jsonDepend"))
		return nil
	}

	if checkOnly {
		if !jsonOutput {
			cmdr.Info.Println(abroot.Trans("upgrade.checkingSystemUpdate"))
		}

		// Check for image updates
		newDigest, res, err := aBsys.CheckUpdate()
		if err != nil {
			cmdr.Error.Println(err)
			return err
		}
		sysAdded, sysUpgraded, sysDowngraded, sysRemoved := []diff.PackageDiff{}, []diff.PackageDiff{}, []diff.PackageDiff{}, []diff.PackageDiff{}
		if res {
			if !jsonOutput {
				cmdr.Info.Println(abroot.Trans("upgrade.systemUpdateAvailable"))
			}

			oldRepo := aBsys.CurImage.Image
			newRepo := settings.GetFullImageName()
			oldRef := "@" + aBsys.CurImage.Digest.String()
			newRef := "@" + newDigest.String()
			sysAdded, sysUpgraded, sysDowngraded, sysRemoved, err = core.BaseImagePackageDiff(
				oldRepo, newRepo, oldRef, newRef, runtime.GOARCH, runtime.GOOS,
			)
			if err != nil {
				cmdr.Error.Println(err)
				return err
			}
			if !jsonOutput {
				err = renderPackageDiff(sysAdded, sysUpgraded, sysDowngraded, sysRemoved)
				if err != nil {
					return err
				}
			}
		} else if !jsonOutput {
			cmdr.Info.Println(abroot.Trans("upgrade.noUpdateAvailable"))
		}

		// Check for package updates
		if !jsonOutput {
			cmdr.Info.Println(abroot.Trans("upgrade.checkingPackageUpdate"))
		}
		ovlAdded, ovlUpgraded, ovlDowngraded, ovlRemoved, err := core.OverlayPackageDiff()
		if err != nil {
			cmdr.Error.Println(err)
			return err
		}

		sumChanges := len(ovlAdded) + len(ovlUpgraded) + len(ovlDowngraded) + len(ovlRemoved)
		if sumChanges == 0 && !jsonOutput {
			cmdr.Info.Println(abroot.Trans("upgrade.noUpdateAvailable"))
		} else if !jsonOutput {
			cmdr.Info.Sprintf(abroot.Trans("upgrade.packageUpdateAvailable"), sumChanges)

			err = renderPackageDiff(ovlAdded, ovlUpgraded, ovlDowngraded, ovlRemoved)
			if err != nil {
				return err
			}
		}

		if jsonOutput {
			var newDigestIfHasUpdate digest.Digest = ""
			if res {
				newDigestIfHasUpdate = newDigest
			}

			out, err := json.Marshal(map[string]any{
				"hasUpdate": res,
				"newDigest": newDigestIfHasUpdate,
				"systemPackageDiff": map[string][]diff.PackageDiff{
					"added":      sysAdded,
					"upgraded":   sysUpgraded,
					"downgraded": sysDowngraded,
					"removed":    sysRemoved,
				},
				"overlayPackageDiff": map[string][]diff.PackageDiff{
					"added":      ovlAdded,
					"upgraded":   ovlUpgraded,
					"downgraded": ovlDowngraded,
					"removed":    ovlRemoved,
				},
			})
			if err != nil {
				cmdr.Error.Println(err)
			}

			fmt.Println(string(out))
		}

		if !res && sumChanges == 0 {
			os.Exit(1) // No update available
		} else {
			os.Exit(0) // Update available
		}
	}

	if !core.RootCheck(false) {
		cmdr.Error.Println(abroot.Trans("upgrade.rootRequired"))
		return nil
	}

	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		cmdr.Error.Println(err)
		return err
	}

	var operation core.ABSystemOperation
	if force {
		operation = core.FORCE_UPGRADE
	} else {
		operation = core.UPGRADE
	}

	cmdr.Info.Println(abroot.Trans("upgrade.checkingSystemUpdate"))
	err = aBsys.RunOperation(operation, deleteOldSystem, dryRun)
	if err != nil {
		if err == core.ErrNoUpdate {
			cmdr.Info.Println(abroot.Trans("upgrade.noUpdateAvailable"))
			return err
		}

		cmdr.Error.Println(err)
		return err
	}

	if dryRun {
		cmdr.Info.Println(abroot.Trans("upgrade.dryRunSuccess"))
	}

	cmdr.Info.Println(abroot.Trans("upgrade.success"))
	os.Exit(0)
	return nil
}

func renderPackageDiff(added, upgraded, downgraded, removed []diff.PackageDiff) error {
	pkgFmt := "%s  '%s' -> '%s'"

	// Calculate largest string for proper alignment
	largestPkgName := 0
	for _, pkgSet := range [][]diff.PackageDiff{added, upgraded, downgraded, removed} {
		for _, pkg := range pkgSet {
			if len(pkg.Name) > largestPkgName {
				largestPkgName = len(pkg.Name)
			}
		}
	}

	for _, pkgSet := range []struct {
		Set    []diff.PackageDiff
		Header string
		Color  cmdr.Color
	}{
		{added, abroot.Trans("upgrade.added"), cmdr.FgGreen},
		{upgraded, abroot.Trans("upgrade.upgraded"), cmdr.FgBlue},
		{downgraded, abroot.Trans("upgrade.downgraded"), cmdr.FgYellow},
		{removed, abroot.Trans("upgrade.removed"), cmdr.FgRed},
	} {
		cmdr.NewStyle(cmdr.Bold, pkgSet.Color).Println(pkgSet.Header + ":")
		bulletItems := []cmdr.BulletListItem{}
		for _, pkg := range pkgSet.Set {
			bulletItems = append(bulletItems, cmdr.BulletListItem{
				Level: 1,
				Text:  fmt.Sprintf(pkgFmt, pkg.Name+strings.Repeat(" ", largestPkgName-len(pkg.Name)), pkg.PreviousVersion, pkg.NewVersion),
			})
		}
		err := cmdr.BulletList.WithItems(bulletItems).Render()
		if err != nil {
			return err
		}
	}

	return nil
}
