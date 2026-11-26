# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Homebrew formula for the openbase CLI. The release workflow fills in the
# version and checksums and attaches the result to each GitHub release as
# openbase.rb; copy that file to Formula/openbase.rb in a tap repository
# (packaging/homebrew/README.md).
class Openbase < Formula
  desc "Self-hosted, Browserbase-compatible browser infrastructure for AI agents"
  homepage "https://github.com/afterfault/openbase"
  version "@VERSION@"
  license "AGPL-3.0-only"

  on_macos do
    on_arm do
      url "https://github.com/afterfault/openbase/releases/download/v@VERSION@/openbase_darwin_arm64.tar.gz"
      sha256 "@SHA256_DARWIN_ARM64@"
    end
    on_intel do
      url "https://github.com/afterfault/openbase/releases/download/v@VERSION@/openbase_darwin_amd64.tar.gz"
      sha256 "@SHA256_DARWIN_AMD64@"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/afterfault/openbase/releases/download/v@VERSION@/openbase_linux_arm64.tar.gz"
      sha256 "@SHA256_LINUX_ARM64@"
    end
    on_intel do
      url "https://github.com/afterfault/openbase/releases/download/v@VERSION@/openbase_linux_amd64.tar.gz"
      sha256 "@SHA256_LINUX_AMD64@"
    end
  end

  def install
    bin.install "openbase"
  end

  def caveats
    <<~EOS
      openbase up needs Docker (Docker Desktop, OrbStack or colima).
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/openbase version")
  end
end
