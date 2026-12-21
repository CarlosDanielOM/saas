import assert from 'node:assert/strict';
import { afterEach, mock, test } from 'node:test';
import { DimafxPlaybackSchema } from '../../schemas/dimafx_playback.schema.js';
import { withDimafxCoverage } from './dimafx-coverage.service.js';

const jobs = (...rows: unknown[]) => mock.method(DimafxPlaybackSchema, 'find', (() => ({
  select: () => ({ lean: async () => rows })
})) as never);
const job = {
  _id: 'bits-1',
  payload: { speechCoverage: { fundedBits: 5, grossCredits: 900, coveredCredits: 800, netCredits: 100 } }
};
const shown = { fundedBits: 5, grossCredits: 900, coveredCredits: 800 };
const row = { id: 'dimafx_tts_bits-1', credits: 100, discount: null, listCredits: null };

afterEach(() => mock.restoreAll());

test('a full-price receipt keeps its Bits breakdown', async () => {
  jobs(job);
  assert.deepEqual(await withDimafxCoverage('c', [row]), [{ ...row, dimafxCoverage: shown }]);
});

test('the logo discount does not hide the Bits breakdown', async () => {
  jobs(job);
  const discounted = { ...row, credits: 90, discount: 'brand_banner', listCredits: 100 };
  assert.deepEqual(await withDimafxCoverage('c', [discounted]), [{ ...discounted, dimafxCoverage: shown }]);
});

test('a receipt that does not match the job shows no breakdown', async () => {
  jobs(job);
  const rows = [
    { ...row, credits: 90 },
    { ...row, credits: 90, discount: 'brand_banner', listCredits: 101 },
    { ...row, credits: 100, discount: 'brand_banner', listCredits: null }
  ];
  assert.deepEqual(await withDimafxCoverage('c', rows), rows);
});

test('rows without DimaFX speech never query the jobs', async () => {
  const find = jobs();
  const rows = [{ id: 'tts_1', credits: 9 }];
  assert.equal(await withDimafxCoverage('c', rows), rows);
  assert.equal(find.mock.callCount(), 0);
});
