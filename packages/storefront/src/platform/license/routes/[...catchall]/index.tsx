import { component$ } from '@qwik.dev/core';
import { type DocumentHead, type RequestHandler } from '@qwik.dev/router';
import { licensePageHead } from '../../variant';
import { useHostVariant } from '../layout';

// Without this route Qwik Router's own "not found" page answers, and it is drawn once and then served to every host.
export const onGet: RequestHandler = ({ status }) => { status(404); };

export default component$(() => {
	const v = useHostVariant();
	return (
		<main class="wrap section">
			<h1>Page not found</h1>
			<p class="lead">There is nothing at this address.</p>
			<a class="btn" href="/">See {v.value.name} licenses</a>
		</main>
	);
});

export const head: DocumentHead = ({ resolveValue, url }) => {
	const base = licensePageHead(resolveValue(useHostVariant), 'Page not found', url);
	return { ...base, meta: [...(base.meta ?? []).filter((m) => m.name !== 'robots'), { name: 'robots', content: 'noindex' }] };
};
