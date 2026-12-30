# Build Envoy with libmesh_envoy.so, without Bazel, from this directory:
#   docker build -t ate-mesh-envoy .
# The dynamic module ABI has no stability promise, so the SDK and the base image
# always have the same Envoy version. The CI tests cover linux/amd64 only.
ARG ENVOY_VERSION=1.40.2

FROM rust:1.99.1-bookworm AS build
ARG ENVOY_VERSION
ARG ENVOY_SHA256=5238e7c8accea26de78c89169945fd47478555852e4e1ae043ab7d13575ffa81
# The build script of the SDK runs bindgen, which needs libclang.
RUN apt-get update && apt-get install -y --no-install-recommends clang libclang-dev \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
# The abi directory of the SDK is a link to the abi directory of the extension.
RUN curl -fsSL -o /tmp/envoy.tar.gz \
        "https://github.com/envoyproxy/envoy/archive/refs/tags/v${ENVOY_VERSION}.tar.gz" \
    && echo "${ENVOY_SHA256}  /tmp/envoy.tar.gz" | sha256sum -c - \
    && mkdir envoy \
    && tar -xzf /tmp/envoy.tar.gz -C envoy --strip-components=4 \
        "envoy-${ENVOY_VERSION}/source/extensions/dynamic_modules/abi" \
        "envoy-${ENVOY_VERSION}/source/extensions/dynamic_modules/sdk/rust" \
    && rm /tmp/envoy.tar.gz
COPY Cargo.toml Cargo.lock exports.map module/
COPY src/ module/src/
# Cargo.toml only lists the dependencies for Bazel. Derive the two crates of the
# BUILD file from it: mesh_core, and the static library that links the SDK.
RUN mkdir core \
    && sed -e 's/^name = "mesh-envoy"$/name = "mesh-core"/' \
        -e 's/^name = "mesh_envoy"$/name = "mesh_core"/' \
        -e 's|^crate-type = .*|path = "../module/src/core.rs"|' \
        module/Cargo.toml >core/Cargo.toml \
    && sed -i -e 's/^crate-type = .*/crate-type = ["staticlib"]/' \
        -e '/^\[dependencies\]$/a mesh-core = { path = "../core" }' \
        -e '/^\[dependencies\]$/a envoy-proxy-dynamic-modules-rust-sdk = { path = "../envoy/sdk/rust" }' \
        module/Cargo.toml
WORKDIR /src/module
# Cargo adds the two local crates to the lock. Each other crate must keep its pin.
RUN grep '^checksum = ' Cargo.lock | sort >/tmp/pins \
    && cargo fetch \
    && grep '^checksum = ' Cargo.lock | sort | comm -13 /tmp/pins - >/tmp/unpinned \
    && if [ -s /tmp/unpinned ]; then echo "Cargo.lock does not pin each crate" >&2; exit 1; fi \
    && cargo build --release --locked
# Link with the C driver, as the BUILD file does. The distroless image has glibc
# only, so the module must not need libgcc_s.so.1 or libstdc++.so.6.
RUN cc -shared -o /libmesh_envoy.so \
        -Wl,--version-script=exports.map -Wl,--gc-sections \
        -Wl,--whole-archive target/release/libmesh_envoy.a -Wl,--no-whole-archive \
        -static-libgcc -Wl,--as-needed -lm -lc \
    && readelf -d /libmesh_envoy.so >/tmp/dynamic \
    && if grep -E 'libgcc_s|libstdc' /tmp/dynamic; then exit 1; fi

# The entry point, the command and the user are those of the base image.
FROM envoyproxy/envoy:distroless-v${ENVOY_VERSION}
ENV ENVOY_DYNAMIC_MODULES_SEARCH_PATH=/usr/lib/envoy
COPY --from=build --chmod=0644 /libmesh_envoy.so /usr/lib/envoy/libmesh_envoy.so
