import { $ } from '@qwik.dev/core';
import { theme } from '~/theme/theme.config';

// 🚀 CROSS-PAGE PERSISTENT CACHE - Survives page refreshes and navigation
// Limit cache size to prevent memory leaks and storage bloat
const MAX_CACHE_SIZE = 100;
const STORAGE_KEY = `${theme.storageNamespace}_cached_images`;

// Load seen images from sessionStorage on initialization
const loadSeenImages = (): Set<string> => {
  if (typeof window === 'undefined') {
    return new Set(); // SSR safety
  }

  try {
    const stored = sessionStorage.getItem(STORAGE_KEY);
    return new Set(stored ? JSON.parse(stored) : []);
  } catch {
    // Storage disabled or corrupted
    return new Set();
  }
};

// Save seen images to sessionStorage
const saveSeenImages = (images: Set<string>) => {
  if (typeof window === 'undefined') {
    return; // SSR safety
  }

  try {
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify([...images].slice(-MAX_CACHE_SIZE)));
  } catch {
    // Storage full or disabled - fail silently
  }
};

// Initialize with persistent data
const seenImages = loadSeenImages();

/**
 * Synchronously checks if an image is likely cached
 * @param src - The image source URL to check
 * @returns boolean - true if likely cached, false if not
 */
export const isImageLikelyCached = (src: string): boolean => {
  try {
    // If we've seen this image before in this session, assume it's cached
    if (seenImages.has(src)) {
      return true;
    }

    const img = new Image();
    img.src = src;

    // If complete immediately and has dimensions, it's cached
    const isCached = img.complete && img.naturalWidth > 0;

    if (isCached) {
      seenImages.add(src);
      saveSeenImages(seenImages); // Persist to storage
    }

    return isCached;
  } catch {
    return false;
  }
};

/**
 * Checks if an image is already cached in the browser
 * @param src - The image source URL to check
 * @returns Promise<boolean> - true if cached, false if not
 */
export const isImageCached = $((src: string): Promise<boolean> => {
  return new Promise((resolve) => {
    // If we've seen this image before in this session, assume it's cached
    if (seenImages.has(src)) {
      resolve(true);
      return;
    }

    const img = new Image();

    // Set up event handlers before setting src
    img.onload = () => {
      // Image loaded successfully - add to persistent cache
      seenImages.add(src);
      saveSeenImages(seenImages);
      resolve(true);
    };

    img.onerror = () => {
      // Image failed to load
      resolve(false);
    };

    // Check if already complete before setting src (in case it's already cached)
    if (img.complete && img.naturalWidth > 0) {
      seenImages.add(src);
      saveSeenImages(seenImages);
      resolve(true);
      return;
    }

    // Set src to trigger load
    img.src = src;

    // Check immediately after setting src for cached images
    setTimeout(() => {
      if (img.complete && img.naturalWidth > 0) {
        seenImages.add(src);
        saveSeenImages(seenImages);
        resolve(true);
      }
    }, 0);
  });
});

/**
 * Applies conditional loading state based on image cache status
 * @param src - The image source URL to check
 * @param setLoading - Function to set loading state
 * @param timeout - Timeout duration for loading state (default: 300ms)
 */
export const applyConditionalLoading = $((
  src: string, 
  setLoading: (loading: boolean) => void, 
  timeout: number = 300
) => {
  isImageCached(src).then((cached) => {
    if (!cached) {
      setLoading(true);
      setTimeout(() => {
        setLoading(false);
      }, timeout);
    }
  });
});
