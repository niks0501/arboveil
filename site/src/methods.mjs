// The install page and the home page offer the same commands; one list keeps them from drifting.
export const managers = [
  { id: 'scoop', title: 'Windows · Scoop', short: 'Windows', needs: 'Requires Scoop and Git. Skip setup if you already added this bucket.',
    setup: 'scoop bucket add arboveil https://github.com/niks0501/scoop-arboveil',
    install: 'scoop install arboveil/arboveil', update: 'scoop update arboveil', uninstall: 'scoop uninstall arboveil' },
  { id: 'brew', title: 'macOS & Linux · Homebrew', short: 'macOS and Linux', needs: 'Requires Homebrew. Review the formula before trusting it. Use its full name.',
    install: 'brew install niks0501/arboveil/arboveil', update: 'brew upgrade niks0501/arboveil/arboveil', uninstall: 'brew uninstall niks0501/arboveil/arboveil' },
  { id: 'npm', title: 'Any OS · npm', short: 'Any (npm)', needs: 'Requires Node.js 18 or newer with npm. The launcher installs the matching @niks0501 platform package.',
    install: 'npm install -g @niks0501/arboveil', update: 'npm update -g @niks0501/arboveil', uninstall: 'npm uninstall -g @niks0501/arboveil' },
];
