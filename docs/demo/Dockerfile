# VHS (Charm's terminal recorder) with what the recorded stowage-deploy run needs on the operator's
# machine: ssh (every command on the box), gpg and gpgv (the provider mirror's key and signature), xorriso
# (the VM module's seed ISO). tofu, stowage and stowage-deploy are mounted by docs/demo/record.sh.
FROM ghcr.io/charmbracelet/vhs:v0.10.0@sha256:e88ed3faa06183a197fd44ded83e706098d9e4038b72da94bcdb9cb9b67e3527
# The image is Debian 12 whose sources name the suite "stable", which has moved on: pinned to
# bookworm, its own release, so nothing of a later one is installed over it.
RUN sed -i 's/^Suites: stable stable-updates$/Suites: bookworm bookworm-updates/; s/^Suites: stable-security$/Suites: bookworm-security/' /etc/apt/sources.list.d/debian.sources \
	&& grep -q '^Suites: bookworm bookworm-updates$' /etc/apt/sources.list.d/debian.sources \
	&& apt-get update && apt-get install -y --no-install-recommends ca-certificates gpg gpgv openssh-client xorriso \
	&& rm -rf /var/lib/apt/lists/*
