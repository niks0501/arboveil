class Arboveil < Formula
  desc "Fast, isolated development worktrees for agents and developers"
  homepage "https://github.com/niks0501/arboveil"
  license "MIT"
  version "0.2.2"

  on_macos do
    on_arm do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_darwin_arm64.tar.gz"
      sha256 "86382caaa4a28dd73fb4ba3ca3e64045d60281daaaaf488e590a165cebf7ef34"
    end
    on_intel do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_darwin_amd64.tar.gz"
      sha256 "f87e07a3dcfa0eec8375f1833dd83aa4f27542720096fdaccc8f7ca38757b7e0"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_linux_arm64.tar.gz"
      sha256 "ca8720049d7c001528e7db22ce802e127418adeef7ed176f77146eb558cae06e"
    end
    on_intel do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_linux_amd64.tar.gz"
      sha256 "265a84b882d912842ba2d8a2b0680006f88fef355bcad97f0fcaef9b6438b15e"
    end
  end

  def install
    bin.install "arboveil"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/arboveil --version")
  end
end
