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
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"testing/fstest"

	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/trianalab/pacto/v4/pkg/sbom"
	"github.com/vanilla-os/abroot/extras/dpkg"
	"github.com/vanilla-os/differ/diff"
	"oras.land/oras-go/v2/registry/remote"
)

const (
	spdxMediaType                   = "application/spdx+json"
	spdxPredicateType               = "https://spdx.dev/Document/v2.3"
	sigstoreBundleMediaType         = "application/vnd.dev.sigstore.bundle.v0.3+json"
	sigstorePredicateTypeAnnotation = "dev.sigstore.bundle.predicateType"
)

// BaseImagePackageDiff retrieves the added, removed, upgraded and downgraded
// base packages (the ones bundled with the image).
func BaseImagePackageDiff(oldRepo, newRepo, oldReference, newReference, arch, osName string) (
	added, upgraded, downgraded, removed []diff.PackageDiff,
	err error,
) {
	oldDigest, err := resolvePlatformDigest(oldRepo, oldReference, arch, osName)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("failed to resolve old platform digest: %w", err)
	}
	newDigest, err := resolvePlatformDigest(newRepo, newReference, arch, osName)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("failed to resolve new platform digest: %w", err)
	}

	oldBytes, err := fetchSPDXSBOMByDigest(oldRepo, oldDigest)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("failed to fetch old SBOM: %w", err)
	}
	newBytes, err := fetchSPDXSBOMByDigest(newRepo, newDigest)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("failed to fetch new SBOM: %w", err)
	}

	oldDoc, err := parseSPDXSBOM(oldBytes)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("failed to parse old SBOM: %w", err)
	}
	newDoc, err := parseSPDXSBOM(newBytes)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("failed to parse new SBOM: %w", err)
	}

	result := sbom.Diff(oldDoc, newDoc)
	if result == nil {
		return added, upgraded, downgraded, removed, nil
	}

	for _, change := range result.Changes {
		switch change.Type {
		case sbom.PackageAdded:
			added = append(added, diff.PackageDiff{
				Name:       change.Package,
				NewVersion: change.NewValue,
			})
		case sbom.PackageRemoved:
			removed = append(removed, diff.PackageDiff{
				Name:            change.Package,
				PreviousVersion: change.OldValue,
			})
		case sbom.PackageModified:
			if change.Field == "version" {
				upgraded = append(upgraded, diff.PackageDiff{
					Name:            change.Package,
					PreviousVersion: change.OldValue,
					NewVersion:      change.NewValue,
				})
			}
		}
	}

	return added, upgraded, downgraded, removed, nil
}

func parseSPDXSBOM(data []byte) (*sbom.Document, error) {
	return sbom.ParseFromFS(fstest.MapFS{
		"sbom/sbom.spdx.json": &fstest.MapFile{Data: data},
	})
}

func resolvePlatformDigest(repoRef, reference, arch, osName string) (digest.Digest, error) {
	ctx := context.Background()
	repo, err := remote.NewRepository(repoRef)
	if err != nil {
		return "", fmt.Errorf("failed to create repository client: %w", err)
	}

	tagDesc, err := repo.Resolve(ctx, reference)
	if err != nil {
		return "", fmt.Errorf("failed to resolve reference %s: %w", reference, err)
	}

	if tagDesc.MediaType != "application/vnd.oci.image.index.v1+json" &&
		tagDesc.MediaType != "application/vnd.docker.distribution.manifest.list.v2+json" {
		return tagDesc.Digest, nil
	}

	rc, err := repo.Fetch(ctx, tagDesc)
	if err != nil {
		return "", fmt.Errorf("failed to fetch index: %w", err)
	}
	defer rc.Close()

	indexData, err := io.ReadAll(rc)
	if err != nil {
		return "", fmt.Errorf("failed to read index: %w", err)
	}

	var index v1.Index
	if err := json.Unmarshal(indexData, &index); err != nil {
		return "", fmt.Errorf("failed to unmarshal index: %w", err)
	}

	for _, manifest := range index.Manifests {
		if manifest.Platform != nil &&
			manifest.Platform.Architecture == arch &&
			manifest.Platform.OS == osName {
			return manifest.Digest, nil
		}
	}

	return "", fmt.Errorf("no manifest found for platform %s/%s", osName, arch)
}

func fetchSPDXSBOMByDigest(repoRef string, imageDigest digest.Digest) ([]byte, error) {
	ctx := context.Background()
	repo, err := remote.NewRepository(repoRef)
	if err != nil {
		return nil, fmt.Errorf("failed to create repository client: %w", err)
	}

	var sbomDesc, sigstoreDesc *v1.Descriptor
	err = repo.Referrers(ctx, v1.Descriptor{Digest: imageDigest}, "", func(referrers []v1.Descriptor) error {
		for i := range referrers {
			ref := referrers[i]
			if ref.ArtifactType == spdxMediaType || ref.MediaType == spdxMediaType {
				sbomDesc = &ref
				return nil
			}
			if ref.ArtifactType == sigstoreBundleMediaType ||
				ref.Annotations[sigstorePredicateTypeAnnotation] == spdxPredicateType {
				sigstoreDesc = &ref
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list referrers: %w", err)
	}
	if sbomDesc == nil {
		sbomDesc = sigstoreDesc
	}
	if sbomDesc == nil {
		return nil, fmt.Errorf("no SPDX SBOM or Sigstore SPDX attestation found for digest %s", imageDigest)
	}

	return fetchSPDXReferrer(ctx, repo, *sbomDesc)
}

func fetchSPDXReferrer(ctx context.Context, repo *remote.Repository, desc v1.Descriptor) ([]byte, error) {
	data, err := fetchDescriptor(ctx, repo, desc)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch SBOM referrer: %w", err)
	}

	if desc.MediaType == spdxMediaType {
		return data, nil
	}
	if desc.MediaType == sigstoreBundleMediaType {
		return extractSPDXFromSigstoreBundle(data)
	}

	var manifest v1.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("failed to parse SBOM referrer manifest: %w", err)
	}

	for _, layer := range manifest.Layers {
		switch layer.MediaType {
		case spdxMediaType:
			return fetchDescriptor(ctx, repo, layer)
		case sigstoreBundleMediaType:
			bundle, err := fetchDescriptor(ctx, repo, layer)
			if err != nil {
				return nil, fmt.Errorf("failed to fetch Sigstore bundle: %w", err)
			}
			return extractSPDXFromSigstoreBundle(bundle)
		}
	}

	return nil, fmt.Errorf("SBOM referrer %s has no SPDX or Sigstore bundle layer", desc.Digest)
}

func fetchDescriptor(ctx context.Context, repo *remote.Repository, desc v1.Descriptor) ([]byte, error) {
	rc, err := repo.Fetch(ctx, desc)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	return io.ReadAll(rc)
}

func extractSPDXFromSigstoreBundle(data []byte) ([]byte, error) {
	var bundle struct {
		DSSEEnvelope struct {
			Payload     string `json:"payload"`
			PayloadType string `json:"payloadType"`
		} `json:"dsseEnvelope"`
	}
	if err := json.Unmarshal(data, &bundle); err != nil {
		return nil, fmt.Errorf("failed to parse Sigstore bundle: %w", err)
	}
	if bundle.DSSEEnvelope.PayloadType != "application/vnd.in-toto+json" {
		return nil, fmt.Errorf("unexpected Sigstore payload type %q", bundle.DSSEEnvelope.PayloadType)
	}

	payload, err := base64.StdEncoding.DecodeString(bundle.DSSEEnvelope.Payload)
	if err != nil {
		return nil, fmt.Errorf("failed to decode Sigstore payload: %w", err)
	}

	var statement struct {
		PredicateType string          `json:"predicateType"`
		Predicate     json.RawMessage `json:"predicate"`
	}
	if err := json.Unmarshal(payload, &statement); err != nil {
		return nil, fmt.Errorf("failed to parse in-toto statement: %w", err)
	}
	if statement.PredicateType != spdxPredicateType {
		return nil, fmt.Errorf("unexpected in-toto predicate type %q", statement.PredicateType)
	}
	if len(statement.Predicate) == 0 || !json.Valid(statement.Predicate) {
		return nil, fmt.Errorf("Sigstore bundle contains an invalid SPDX predicate")
	}

	return statement.Predicate, nil
}

// OverlayPackageDiff retrieves the added, removed, upgraded and downgraded
// overlay packages (the ones added manually via `abroot pkg add`).
func OverlayPackageDiff() (
	added, upgraded, downgraded, removed []diff.PackageDiff,
	err error,
) {
	PrintVerboseInfo("OverlayPackageDiff", "running...")

	pkgM, err := NewPackageManager(false)
	if err != nil {
		PrintVerboseErr("OverlayPackageDiff", 0, err)
		return
	}

	addedPkgs, err := pkgM.GetAddPackages()
	if err != nil {
		PrintVerboseErr("PackageDiff.OverlayPackageDiff", 0, err)
		return
	}

	localAddedVersions := dpkg.DpkgBatchGetPackageVersion(addedPkgs)
	localAdded := map[string]string{}
	for i := 0; i < len(addedPkgs); i++ {
		if localAddedVersions[i] != "" {
			localAdded[addedPkgs[i]] = localAddedVersions[i]
		}
	}

	remoteAdded := map[string]string{}
	var pkgInfo map[string]interface{}
	for pkgName := range localAdded {
		pkgInfo, err = GetRepoContentsForPkg(pkgName)
		if err != nil {
			PrintVerboseErr("PackageDiff.OverlayPackageDiff", 1, err)
			return
		}
		version, ok := pkgInfo["version"].(string)
		if !ok {
			err = fmt.Errorf("unexpected value when retrieving upstream version of '%s'", pkgName)
			return
		}
		remoteAdded[pkgName] = version
	}

	added, upgraded, downgraded, removed = diff.DiffPackages(localAdded, remoteAdded)
	return
}
