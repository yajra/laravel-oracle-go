#!/usr/bin/env bash
set -euo pipefail

cd "$RUNNER_TEMP"
# Test each server with a matching Oracle Client.
case "$DB_SERVER_VERSION" in
  21c)
    release=2124000
    version=21.24.0.0.0dbru
    client="$RUNNER_TEMP/instantclient_21_24"
    basic=e384447b08e8242b80b3f225703312e66c8fd522e1450c93f774b9545744d87e
    tools=ef7c3f95d752c435c841cce8b4afc902c721c4edcfbc64cc2a546d68b7140617
    ;;
  26ai)
    release=2326100
    version=23.26.1.0.0
    client="$RUNNER_TEMP/instantclient_23_26"
    basic=d6715e404a35b3a538280b78df6f7ee59da83a9d36b596218fd264051db977f3
    tools=df8a72531c7bb9b813ad30aab473883cc1a0edb692d65094b828270516d8477d
    ;;
  *) echo "Unsupported Oracle version $DB_SERVER_VERSION" >&2; exit 1 ;;
esac

base="https://download.oracle.com/otn_software/linux/instantclient/$release"
curl -fsSL --retry 3 "$base/instantclient-basic-linux.x64-$version.zip" -o basic.zip
echo "$basic  basic.zip" | sha256sum --check
unzip -oq basic.zip
test -f "$client/libclntsh.so"

# The matching Oracle Client utilities exercise the optional schema commands.
curl -fsSL --retry 3 "$base/instantclient-tools-linux.x64-$version.zip" -o tools.zip
echo "$tools  tools.zip" | sha256sum --check
unzip -oq tools.zip
test -x "$client/exp"
test -x "$client/imp"

# Ubuntu 24.04 ships libaio with the time64 suffix. OCI requests libaio.so.1.
library=/usr/lib/x86_64-linux-gnu/libaio.so.1t64
if [[ ! -f $library ]]; then
  # A third-party apt feed on hosted runners may be temporarily unavailable.
  # Only Ubuntu's signed package index is needed for libaio.
  ubuntu=(-o Dir::Etc::sourcelist=/etc/apt/sources.list.d/ubuntu.sources
          -o Dir::Etc::sourceparts=- -o APT::Get::List-Cleanup=0)
  sudo apt-get "${ubuntu[@]}" update -qq
  sudo apt-get "${ubuntu[@]}" install -y --no-install-recommends libaio1t64
fi
test -f "$library"
ln -s "$library" "$client/libaio.so.1"
echo "OCI_LIB_DIR=$client" >> "$GITHUB_ENV"
echo "LD_LIBRARY_PATH=$client${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}" >> "$GITHUB_ENV"
