#!/bin/sh
# Writes the check sums and the Homebrew formula for what `build.sh --all` made: dist/SHA256SUMS and
# dist/offlap.rb. The formula goes to the tap by hand. $1 = the tag of the release.
set -eu
tag=${1:?usage: formula.sh vX.Y.Z}
cd "$(dirname "$0")/../dist"
if command -v sha256sum >/dev/null; then sum=sha256sum; else sum="shasum -a 256"; fi
$sum offlap-linux-amd64.tar.gz offlap-linux-arm64.tar.gz offlap-darwin-arm64.tar.gz offlap-darwin-amd64.tar.gz >SHA256SUMS

file() { # OS ARCH
	cat <<END
      url "https://github.com/pipzic/offlap/releases/download/$tag/offlap-$1-$2.tar.gz"
      sha256 "$(sed -n "s/ .*offlap-$1-$2.tar.gz\$//p" SHA256SUMS)"
END
}

cat >offlap.rb <<END
class Offlap < Formula
  desc "Run tests and builds on another machine over SSH"
  homepage "https://github.com/pipzic/offlap"
  version "${tag#v}"
  license "Apache-2.0"

  on_macos do
    on_arm do
$(file darwin arm64)
    end
    on_intel do
$(file darwin amd64)
    end
  end

  on_linux do
    on_arm do
$(file linux arm64)
    end
    on_intel do
$(file linux amd64)
    end
  end

  def install
    bin.install "offlap"
    pkgshare.install "skills"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/offlap version")
  end
end
END
