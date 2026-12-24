import { ssrRenderToDom } from '@qwik.dev/core/testing';
import { describe, expect, it } from 'vitest';
import { ProductImageModal } from './ProductImageModal';

const render = async (index: number, count: number) => (await ssrRenderToDom(
  <ProductImageModal
    product={{ name: 'Anzu' }} orderedAssets={{ value: Array.from({ length: count }, (_, i) => ({ preview: `/assets/${i}.webp` })) }}
    modalImageIndex={{ value: index }} modalImageSrc={{ value: `/assets/${index}.webp?preset=modal` }} isImageLoading={{ value: false }}
    closeImageModal={undefined} navigateModal={undefined}
  />, {})).document;

describe('product image zoom', () => {
  it('is a named dialog with a named close button', async () => {
    const d = await render(0, 1);
    expect(d.querySelector('dialog')?.getAttribute('aria-label')).toBe('Anzu images, enlarged');
    expect(d.querySelector('button[aria-label="Close"]')).toBeTruthy();
    expect(d.querySelector('button[aria-label="Next image"]')).toBeFalsy();
  });
  it('keeps both arrows at the first and the last picture', async () => {
    for (const index of [0, 2]) {
      const d = await render(index, 3);
      expect(d.querySelector('button[aria-label="Previous image"]')).toBeTruthy();
      expect(d.querySelector('button[aria-label="Next image"]')).toBeTruthy();
    }
  });
});
