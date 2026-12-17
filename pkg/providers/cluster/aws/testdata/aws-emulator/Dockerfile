# AWS Emulator (https://github.com/aws/aws-emulator) for the integration tests
# in this package. Upstream publishes no image and no versioned package, only
# LTS/latest, so the checksums below pin the 1.0.1296.1 package and fail the
# build once upstream replaces it. To bump: download both RPMs, then update the
# version and both checksums.
FROM public.ecr.aws/amazonlinux/amazonlinux:2023-minimal@sha256:25794959aab7b0b78fc72e6d4efc8231edb514e90b776be67dd693d2f7ecbd84 AS base

FROM base AS rpm-amd64
ADD --checksum=sha256:fb06b59862db90132a4868d41c838cfe655d3d8eae9d0441e01cdd056aff9c8e \
    https://downloads.aws.com/aws-emulator/packages/aws-emulator/LTS/latest/aws-emulator-x86_64.rpm /tmp/aws-emulator.rpm

FROM base AS rpm-arm64
ADD --checksum=sha256:8704716ab40ff31c617624c3ce96b183e56939c5c93962afc3dca0c027592633 \
    https://downloads.aws.com/aws-emulator/packages/aws-emulator/LTS/latest/aws-emulator-aarch64.rpm /tmp/aws-emulator.rpm

FROM rpm-${TARGETARCH}
RUN rpm -i /tmp/aws-emulator.rpm && rm /tmp/aws-emulator.rpm \
    && mkdir -p /home/emulator && chown 1000 /home/emulator
USER 1000
ENV HOME=/home/emulator EMULATOR_BIND_ADDRESS=0.0.0.0 EMULATOR_TELEMETRY=off
ENTRYPOINT ["aws-emulator", "--telemetry", "off"]
