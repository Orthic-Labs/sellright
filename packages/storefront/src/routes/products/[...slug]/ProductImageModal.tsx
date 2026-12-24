import { component$, useSignal, useVisibleTask$ } from '@qwik.dev/core';
import { OptimizedImage } from '~/components/ui/LazyImage';
import { openModalDialog } from '~/utils/modal-dialog';

export const ProductImageModal = component$((props: Record<string, any>) => {
  const {
    closeImageModal,
    isImageLoading,
    modalImageIndex,
    modalImageSrc,
    navigateModal,
    orderedAssets,
    product,
  } = props;
  const dialogRef = useSignal<HTMLDialogElement>();
  const closeRef = useSignal<HTMLButtonElement>();
  // document-ready: a dialog that is not open yet has no box, so the default (on visible) would never run.
  useVisibleTask$(({ cleanup }) => {
    if (dialogRef.value) cleanup(openModalDialog(dialogRef.value, closeRef.value));
  }, { strategy: 'document-ready' });
  return (
    // onClose$: the browser closes a modal dialog itself on Escape or a back gesture. The handler can run after the zoom
    // has been opened again; a dialog that is open by then stays.
    <dialog class="sr-modal" ref={dialogRef} aria-label={`${product.name} images, enlarged`}
      onClose$={(_, dialog: HTMLDialogElement) => { if (!dialog.open) closeImageModal(); }}
      onClick$={e => { if (e.target === e.currentTarget) closeImageModal(); }}
    >
      <button ref={closeRef} type="button" class="sr-modal-close" onClick$={closeImageModal} aria-label="Close">x</button>
      <div class="sr-modal-inner">
        {isImageLoading.value && <div class="sr-img-loading"><div class="sr-spinner" /></div>}
        <OptimizedImage
          src={modalImageSrc.value}
          alt={`${product.name} enlarged view ${modalImageIndex.value + 1} of ${orderedAssets.value.length}`}
          loading="eager"
          responsive="productMain"
          onClick$={e => e.stopPropagation()}
        />
      </div>
      {orderedAssets.value.length > 1 && (
        <>
          {/* Both stay at the first and last picture (they wrap, as the arrow keys do), so focus never loses its control. */}
          <button type="button" class="sr-modal-nav sr-modal-prev"
            onClick$={e => { e.stopPropagation(); navigateModal('prev'); }}
            aria-label="Previous image">
            <svg aria-hidden="true" width="22" height="22" fill="none" stroke="currentColor" stroke-width="1.5" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" d="M15 19l-7-7 7-7"/>
            </svg>
          </button>
          <button type="button" class="sr-modal-nav sr-modal-next"
            onClick$={e => { e.stopPropagation(); navigateModal('next'); }}
            aria-label="Next image">
            <svg aria-hidden="true" width="22" height="22" fill="none" stroke="currentColor" stroke-width="1.5" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" d="M9 5l7 7-7 7"/>
            </svg>
          </button>
          <div class="sr-modal-counter" aria-live="polite">
            {modalImageIndex.value + 1} / {orderedAssets.value.length}
          </div>
        </>
      )}
    </dialog>
  );
});
