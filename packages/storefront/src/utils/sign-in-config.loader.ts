import { routeLoader$ } from '@qwik.dev/router';
import { signInConfigForHost } from '~/utils/social-sign-in.server';
import { validatedRequestHost } from '~/utils/trusted-request.server';

/**
 * What this host's store offers at sign-in and where it sends a customer afterwards, read by the server so that the page
 * neither shows a button late nor waits to leave. Each route that signs someone in re-exports it.
 */
export const useSignInConfig = routeLoader$(async ({ request }) =>
	signInConfigForHost(
		validatedRequestHost({ host: request.headers.get('host') ?? undefined, 'x-forwarded-host': request.headers.get('x-forwarded-host') ?? undefined }),
	),
	// Serialized into the page: read after load, the default ('never') fetched it again (#362).
	{ serializationStrategy: 'always' },
);
