import {
	DEFAULT_METADATA_DESCRIPTION,
	DEFAULT_METADATA_IMAGE,
	DEFAULT_METADATA_TITLE,
	DEFAULT_METADATA_URL,
	DEFAULT_CURRENCY,
} from '~/constants';
import { ENV_VARIABLES } from '~/env';
import { ActiveCustomer, FacetWithValues } from '~/types';

export const getRandomInt = (max: number) => Math.floor(Math.random() * max);

export { formatPrice, formatShippingPrice } from './price-format';

export function formatCustomPrice(value = 0, currencyCode?: string) {
	return new Intl.NumberFormat('en-US', {
		style: 'currency',
		currency: currencyCode || DEFAULT_CURRENCY,
		minimumFractionDigits: 0,
		maximumFractionDigits: 0,
	}).format(value);
}

export const enableDisableFacetValues = (_facetValues: FacetWithValues[], ids: string[]) => {
	const facetValueIds: string[] = [];
	const facetValues = _facetValues.map((facet) => {
		facet.values = facet.values.map((value) => {
			if (ids.includes(value.id)) {
				facetValueIds.push(value.id);
				value.selected = true;
			} else {
				value.selected = false;
			}
			return value;
		});
		return facet;
	});
	return { facetValues, facetValueIds };
};

export const changeUrlParamsWithoutRefresh = (collectionSlug: string, facetValueIds: string[], term: string) => {
  const params = new URLSearchParams();
  if (term) {
    params.set('q', term);
  }
  if (facetValueIds && facetValueIds.length > 0) {
    params.set('f', facetValueIds.join('-'));
  }
  if (collectionSlug) {
    params.set('c', collectionSlug);
  }

  const queryString = params.toString();
  const newUrl = `${window.location.origin}${window.location.pathname}${queryString ? `?${queryString}` : ''}`;

  return window.history.pushState('', '', newUrl);
};

// Browser-writable utility for non-sensitive preferences only. Auth/session
// tokens must be set server-side as HttpOnly cookies.
export const setCookie = (name: string, value: string, days: number) => {
	let expires = '';
	if (days) {
		const date = new Date();
		date.setTime(date.getTime() + days * 24 * 60 * 60 * 1000);
		expires = '; expires=' + date.toUTCString();
	}
	// Always enforce Secure+SameSite=Strict when running over HTTPS (production).
	// VITE_SECURE_COOKIE=true also enables this for non-https dev tunnels if needed.
	const isHttps =
		typeof window !== 'undefined' && window.location.protocol === 'https:';
	const secureCookie =
		isHttps || isEnvVariableEnabled('VITE_SECURE_COOKIE')
			? ' Secure; SameSite=Strict;'
			: '';
	document.cookie = name + '=' + (value || '') + expires + `;${secureCookie} path=/`;
};

export const getCookie = (name: string) => {
	const keyValues = document.cookie.split(';');
	let result = '';
	keyValues.forEach((item) => {
		const eqIndex = item.indexOf('=');
		if (eqIndex === -1) return;
		const key = item.substring(0, eqIndex).trim();
		const value = item.substring(eqIndex + 1);
		if (key === name) {
			result = value;
		}
	});
	return result;
};

export const cleanUpParams = (params: Record<string, string>) => {
	if ('slug' in params && params.slug[params.slug.length - 1] === '/') {
		params.slug = params.slug.slice(0, params.slug.length - 1);
	}
	return params;
};

export const isEnvVariableEnabled = (envVariable: keyof typeof ENV_VARIABLES) =>
	ENV_VARIABLES[envVariable] === 'true';

export const fullNameWithTitle = ({
	title,
	firstName,
	lastName,
}: Pick<ActiveCustomer, 'title' | 'firstName' | 'lastName'>): string => {
	return [title, firstName, lastName].filter((x) => !!x).join(' ');
};

/** A day as the site writes it: "Dec 26, 2026". */
export const formatDate = (dateString: string | null) => {
	if (!dateString) return 'Not yet placed';
	try {
		const date = new Date(dateString);
		if (isNaN(date.getTime())) return 'Invalid Date';
		return date.toLocaleDateString('en-US', { year: 'numeric', month: 'short', day: 'numeric' });
	} catch {
		return 'Invalid Date';
	}
};

export const generateDocumentHead = (
	url = DEFAULT_METADATA_URL,
	title = DEFAULT_METADATA_TITLE,
	description = DEFAULT_METADATA_DESCRIPTION,
	image = DEFAULT_METADATA_IMAGE
) => {
	const OG_METATAGS = [
		{ property: 'og:type', content: 'website' },
		{ property: 'og:url', content: url },
		{ property: 'og:title', content: title },
		{
			property: 'og:description',
			content: description,
		},
		{
			property: 'og:image',
			content: image ? image + '?preset=xl' : undefined,
		},
	];
	const TWITTER_METATAGS = [
		{ property: 'twitter:card', content: 'summary_large_image' },
		{ property: 'twitter:url', content: url },
		{ property: 'twitter:title', content: title },
		{
			property: 'twitter:description',
			content: description,
		},
		{
			property: 'twitter:image',
			content: image ? image + '?preset=xl' : undefined,
		},
	];
	return { title, meta: [...OG_METATAGS, ...TWITTER_METATAGS] };
};
