# Suchi ships two runtime targets:
#   standard: broad format support with Tesseract OCR
#   full:     the standard application plus OCRmyPDF archives
#
# Base images are digest-pinned to bound the toolchain and runtime starting
# points. Runtime packages still resolve from live Alpine and Debian repositories,
# so a source tag alone does not guarantee a byte-for-byte identical rebuild.

ARG RUST_IMAGE=rust:1.100.1-alpine@sha256:1906bb6dd3d6de828a5b0707f06fb35c1f1de4e79c3bceb0193df54e7caa6d32
ARG ALPINE_IMAGE=alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
ARG GO_IMAGE=golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa
ARG DEBIAN_IMAGE=debian:bookworm-20261218-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
ARG BUN_IMAGE=oven/bun:1.4.5-alpine@sha256:da816670775f4c2b4e990b6b1847cf5540dcdc721a42033dd331ce7a88ba6a3b

# Build the browser application from source. Bun and node_modules remain in this
# stage; only Vite's generated output crosses into the Go builder.
FROM --platform=$BUILDPLATFORM ${BUN_IMAGE} AS ui-build
USER root
WORKDIR /home/bun/app
RUN chown bun:bun /home/bun/app
USER bun
COPY --chown=bun:bun ui/package.json ui/bun.lock ./
RUN bun install --frozen-lockfile
COPY --chown=bun:bun ui/ ./
RUN bun run build


# Build the pinned anydoc converter once for both runtime images. The readable
# tag is audited by hack/pin-bumper.sh; the resolved commit controls checkout.
FROM ${RUST_IMAGE} AS anydoc-build
ARG ANYDOC_TAG=v0.2.4
ARG ANYDOC_COMMIT=42bf1c5ecdde9eb0d96d6bd75a9e6698cf93b14c
ARG TARGETARCH

RUN apk add --no-cache git musl-dev pkgconfig
WORKDIR /src

RUN git init . && \
    git remote add origin https://github.com/firecrawl/anydoc.git && \
    git fetch --depth 1 origin "${ANYDOC_COMMIT}" && \
    git checkout --detach FETCH_HEAD && \
    test "$(git rev-parse HEAD)" = "${ANYDOC_COMMIT}"

RUN --mount=type=cache,id=anydoc-cargo-${TARGETARCH},target=/var/cache/cargo,sharing=locked \
    --mount=type=cache,id=anydoc-target-${TARGETARCH},target=/src/target,sharing=locked \
    CARGO_HOME=/var/cache/cargo cargo build --locked --release --example convert && \
    cp target/release/examples/convert /out-anydoc

RUN strip /out-anydoc && \
    if [ -s LICENSE ]; then cp LICENSE /out-anydoc-license; \
    elif [ -s LICENSE-MIT ]; then cp LICENSE-MIT /out-anydoc-license; \
    else echo "anydoc license file not found" >&2; exit 1; fi

# Export the same files for standalone downloads and runtime images. Releases
# replace this stage with an `anydoc` named context from verified job artifacts.
FROM scratch AS anydoc
ARG TARGETARCH
COPY --from=anydoc-build --chmod=0755 /out-anydoc /${TARGETARCH}/anydoc
COPY --from=anydoc-build /out-anydoc-license /${TARGETARCH}/LICENSE

# Extract the Perl library used by the standard image to read Outlook .msg
# files. Keeping this in a build stage avoids shipping wget and the tarball.
FROM ${ALPINE_IMAGE} AS msgconvert-build
ARG MSGCONVERT_VERSION=0.921
ARG MSGCONVERT_SHA256=fb4abeea14cda51c1e60bc211cf9521bbbaae74b84118ca6d58f0a7223680388

RUN apk add --no-cache ca-certificates
WORKDIR /src

RUN wget -q -O source.tar.gz \
      "https://cpan.metacpan.org/authors/id/M/MV/MVZ/Email-Outlook-Message-${MSGCONVERT_VERSION}.tar.gz" && \
    echo "${MSGCONVERT_SHA256}  source.tar.gz" | sha256sum -c - && \
    tar -xzf source.tar.gz && \
    mkdir -p /out && \
    cp -R "Email-Outlook-Message-${MSGCONVERT_VERSION}/lib/Email/Outlook" /out/Outlook

# Compile the static Suchi binary. The Go build stage records and verifies the
# source and bundle hashes before embedding the generated browser application.
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG VERSION=dev
ARG REVISION

WORKDIR /src

COPY go.mod go.sum go.work go.work.sum* ./
COPY plugin-api plugin-api
COPY core core
COPY plugins plugins
COPY distro distro
COPY hack hack
COPY ui ui
COPY --from=ui-build /home/bun/app/dist core/ui/spa/dist

ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go run ./hack/ui-assets write ui core/ui/spa/dist && \
    go run ./hack/ui-assets verify ui core/ui/spa/dist && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags=embedded_ui -trimpath \
      -ldflags="-s -w -X main.version=${VERSION} -X main.revision=${REVISION}" -o /out/suchi ./distro/cmd/suchi

# Full runtime: Debian packages OCRmyPDF and its archive-processing stack.
FROM ${DEBIAN_IMAGE} AS full

# Bootstrap TLS before downloading the runtime toolchain. Debian's signed
# indexes still verify package hashes, while HTTPS avoids stale proxy payloads.
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates && \
    sed -i 's|http://deb.debian.org|https://deb.debian.org|g' /etc/apt/sources.list.d/debian.sources && \
    apt-get update && \
    apt-get install -y --no-install-recommends \
      djvulibre-bin \
      imagemagick \
      libemail-address-perl \
      libemail-outlook-message-perl \
      libheif1 \
      ocrmypdf \
      poppler-utils \
      qpdf \
      tesseract-ocr \
      zbar-tools \
    && rm -rf /var/lib/apt/lists/*

# Suchi encodes raster images as PDFs; PDF decoding (including coder aliases)
# stays with Poppler.
RUN sed -i 's|<policy domain="coder" rights="none" pattern="PDF" />|<policy domain="coder" rights="write" pattern="{PDF,PDFA,AI,EPDF,POCKETMOD}" />|; /<\/policymap>/i\  <policy domain="coder" rights="none" pattern="{PS,PS2,PS3,EPS,EPS2,EPS3,EPSF,EPSI,EPI,XPS}" />' /etc/ImageMagick-6/policy.xml
RUN useradd -u 65532 -m -s /usr/sbin/nologin suchi && \
    mkdir -p /usr/local/share/licenses/anydoc /usr/local/share/licenses/suchi && \
    mkdir -p /data && chown 65532:65532 /data && chmod 0750 /data

COPY --from=build /out/suchi /usr/local/bin/suchi
ARG TARGETARCH
COPY --from=anydoc --chmod=0755 /${TARGETARCH}/anydoc /usr/local/bin/anydoc
COPY --from=anydoc --chmod=0644 /${TARGETARCH}/LICENSE /usr/local/share/licenses/anydoc/LICENSE
COPY --chmod=0644 LICENSE NOTICE /usr/local/share/licenses/suchi/

RUN ln -s suchi /usr/local/bin/suchi-mcp

USER 65532:65532
EXPOSE 8000
VOLUME ["/data"]
ENV DATA_DIR=/data LISTEN_ADDR=:8000 OCR_ENGINE=ocrmypdf

ENTRYPOINT ["/usr/local/bin/suchi"]
CMD ["serve"]
HEALTHCHECK --interval=30s --retries=3 CMD ["/usr/local/bin/suchi", "healthcheck"]

# Standard runtime: keep this last so `docker build .` produces the default
# image without requiring an explicit target.
FROM ${ALPINE_IMAGE} AS standard
RUN apk add --no-cache \
      ca-certificates \
      djvulibre \
      imagemagick \
      imagemagick-heic \
      imagemagick-pdf \
      perl \
      perl-email-mime \
      perl-io-string \
      perl-ole-storage_lite \
      poppler-utils \
      qpdf \
      tesseract-ocr \
      tesseract-ocr-data-eng \
      zbar

RUN sed -i '/<\/policymap>/i\  <policy domain="coder" rights="write" pattern="{PDF,PDFA,AI,EPDF,POCKETMOD}" />\n  <policy domain="coder" rights="none" pattern="{PS,PS2,PS3,EPS,EPS2,EPS3,EPSF,EPSI,EPI,XPS}" />' /etc/ImageMagick-7/policy.xml

RUN adduser -D -u 65532 -s /sbin/nologin suchi && \
    mkdir -p /usr/local/share/licenses/anydoc /usr/local/share/licenses/suchi /usr/local/share/doc/suchi-msgconvert && \
    mkdir -p /data && chown 65532:65532 /data && chmod 0750 /data

COPY --from=build /out/suchi /usr/local/bin/suchi
ARG TARGETARCH
COPY --from=anydoc --chmod=0755 /${TARGETARCH}/anydoc /usr/local/bin/anydoc
COPY --from=anydoc --chmod=0644 /${TARGETARCH}/LICENSE /usr/local/share/licenses/anydoc/LICENSE
COPY --chmod=0644 LICENSE NOTICE /usr/local/share/licenses/suchi/
COPY --from=msgconvert-build /out/Outlook /usr/local/share/perl5/site_perl/Email/Outlook
COPY --chmod=0755 packaging/msgconvert/msgconvert /usr/local/bin/msgconvert
COPY --chmod=0644 packaging/msgconvert/NOTICE /usr/local/share/doc/suchi-msgconvert/NOTICE

RUN ln -s suchi /usr/local/bin/suchi-mcp

USER 65532:65532
EXPOSE 8000
VOLUME ["/data"]
ENV DATA_DIR=/data LISTEN_ADDR=:8000 OCR_ENGINE=tesseract

ENTRYPOINT ["/usr/local/bin/suchi"]
CMD ["serve"]
HEALTHCHECK --interval=30s --retries=3 CMD ["/usr/local/bin/suchi", "healthcheck"]
