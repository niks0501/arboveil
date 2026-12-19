export { default as examples } from './examples.json' with { type: 'json' };
export { default as lab } from './lab.json' with { type: 'json' };
export { release, sample } from './sample.mjs';

export const provenance = {
  examples: 'Full JSON from Arboveil 0.2.0 on Windows amd64. The disposable root appears as C:\\lab. These are separate examples, not commands to run in sequence. Some change files or remove data. A suggested fix is CLI output, not permission to force a removal.',
  lab: 'Simulation using independent captures of the tagged Node.js fixture. Each replay starts fresh with two worktrees and a dedicated local proxy. The HTTP body and CLI output are separate observations. Paths are sanitized; addresses, ports, times and process IDs will vary.',
  test: 'TestSchemasCompileAndValidateAllOutputs',
};
