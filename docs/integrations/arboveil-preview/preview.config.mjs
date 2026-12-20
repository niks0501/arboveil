import { target, verifiedOrigin } from './target.mjs';

const { PREVIEW_TARGET, PREVIEW_HEADING, ARBOVEIL_ORIGIN } = process.env;
if (!PREVIEW_TARGET || !PREVIEW_HEADING?.trim()) throw new Error('Use the preview launcher');
const current = target(JSON.parse(PREVIEW_TARGET).root);

export default {
  testMatch: '**/preview.check.mjs',
  outputDir: './preview-results',
  use: { baseURL: verifiedOrigin(current, PREVIEW_TARGET, ARBOVEIL_ORIGIN) },
};
