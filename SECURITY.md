# Security policy

## Reporting a vulnerability

Report a vulnerability privately, through this repository's **Security** tab → **Report a
vulnerability**. Never report one in a public issue, discussion or pull request.

A useful report gives:

- the release you tested;
- what an attacker needs, and what they gain;
- the steps to reproduce it.

We acknowledge the report and agree a disclosure date with you. Once a fixed release is out, we
publish a security advisory that credits you, unless you ask us not to.

## Supported versions

stowage-deploy is released continuously, with no long-term support line. A security fix ships, free
of charge, in a new release; earlier releases are not patched. Use the latest release.

## Verifying a release

Each release carries `stowage-deploy_<x.y.z>_<os>_<arch>.tar.gz`,
`stowage-deploy_<x.y.z>_SHA256SUMS`, and `stowage-deploy_<x.y.z>_SHA256SUMS.sigstore.json`: the
checksums signed keyless by this repository's release workflow from the release's tag (ECDSA P-384,
SHA-384). Check them with cosign v3, then the archive against them:

```sh
v=<x.y.z>
cosign verify-blob stowage-deploy_${v}_SHA256SUMS --bundle stowage-deploy_${v}_SHA256SUMS.sigstore.json \
  --certificate-identity https://github.com/norvexlabs/stowage-deploy/.github/workflows/release.yml@refs/tags/v${v} \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --check --ignore-missing stowage-deploy_${v}_SHA256SUMS
```

From 0.10.1 on, each archive also has a build provenance attestation, which names the commit and the
workflow run that built it. Check it with the GitHub CLI (2.68 or later):

```sh
gh attestation verify stowage-deploy_${v}_<os>_<arch>.tar.gz --repo norvexlabs/stowage-deploy \
  --signer-workflow norvexlabs/stowage-deploy/.github/workflows/release.yml --source-ref refs/tags/v${v}
```

Each binary keeps its symbol table and is refused at release when govulncheck finds a known
vulnerable function linked in it.

## Scope

This policy covers what this repository ships: the `stowage-deploy` binaries. A vulnerability in a
third-party component (a base image, a dependency, OpenTofu, the providers and Stowage releases it
runs) goes to that component's maintainers; tell us too if a release of ours ships it.
