class Arboveil < Formula
  desc "Fast, isolated development worktrees for agents and developers"
  homepage "https://github.com/niks0501/arboveil"
  license "MIT"
  version "0.3.0"

  on_macos do
    on_arm do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_darwin_arm64.tar.gz"
      sha256 "30949e0ed7647167df52692856e675eef362159f52a340aaf06a5a04f693ed3e"
    end
    on_intel do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_darwin_amd64.tar.gz"
      sha256 "476ed0cdecb916741c2b77a70b0de038c1063d4693cb5f3f5046637cb6275946"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_linux_arm64.tar.gz"
      sha256 "0e6542639d1267515477dd3cde8e9383dea66abd20b134a497fe22d5fc25b147"
    end
    on_intel do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_linux_amd64.tar.gz"
      sha256 "cfe25126318a97d1b2f618ece16874504392480feb231f7a66c2d2ca2b218a16"
    end
  end

  def install
    bin.install "arboveil"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/arboveil --version")
  end
end
