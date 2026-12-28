#!/bin/bash
#
# build-image.sh: builds the Tart VM image for the macOS jobs by hand. Run it
# ON the Mac with Tart, as the user who owns the VMs. The host agent does the
# same when the broker asks for the image. The scripts and the settings are in
# sandbox/internal/hostlink/vmimage, because they are a part of the host agent.
set -eu
exec /bin/bash "$(cd "$(dirname "$0")/../.." && pwd)/sandbox/internal/hostlink/vmimage/build-image.sh" "$@"
