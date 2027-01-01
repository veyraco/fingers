# The machine that runs the measured set: the tools that "tasks check" needs and a user without rights. It holds no
# program of this repository and no key, and copies nothing in, so it is built without a context:
#
#   docker build --tag taskset-machine - < Dockerfile
#
# The base image brings sh, bash, make, cc and go. It is pinned by digest; python3 and rustc come from the packages of
# its distribution, whose versions are not pinned. How the set is run: docs/built/FX-165.md.
FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50

RUN apt-get update \
	&& apt-get install --yes --no-install-recommends ca-certificates python3 rustc \
	&& rm -rf /var/lib/apt/lists/*

RUN useradd --create-home --uid 10001 runner
USER runner
WORKDIR /home/runner
# The jobs are built with the Go of this image; no other one is fetched.
ENV GOTOOLCHAIN=local HOME=/home/runner
