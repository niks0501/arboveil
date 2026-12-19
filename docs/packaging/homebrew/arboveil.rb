class Arboveil < Formula
  desc "Fast, isolated development worktrees for agents and developers"
  homepage "https://github.com/niks0501/arboveil"
  license "MIT"
  version "0.2.0"

  on_macos do
    on_arm do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_darwin_arm64.tar.gz"
      sha256 "67cb592b459831d3d96148b4dda4d2b2320f17704323807795f0df2869a9cab2"
    end
    on_intel do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_darwin_amd64.tar.gz"
      sha256 "dcc98b9dc6f92e8788fdbbd80d6bdb6b567663abcffbed7de609cf577d604af3"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_linux_arm64.tar.gz"
      sha256 "ed66e56ed90026a557a803594b24ea56173c0c4107876ad9c81b0f13351ba3cc"
    end
    on_intel do
      url "https://github.com/niks0501/arboveil/releases/download/v#{version}/arboveil_#{version}_linux_amd64.tar.gz"
      sha256 "5fa063248037fa0ae9d937724a2bbfdf3d6e5858d09fc75c544cce0ecbb9f62b"
    end
  end

  def install
    bin.install "arboveil"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/arboveil --version")
  end
end
