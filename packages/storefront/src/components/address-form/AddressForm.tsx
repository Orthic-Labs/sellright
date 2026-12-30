import { component$, useContext, useSignal, $, type QRL, type Signal, useStore, useTask$, useOnDocument } from '@qwik.dev/core';
import { APP_STATE, CUSTOMER_NOT_DEFINED_ID } from '~/constants';
import { ShippingAddress } from '~/types';
import { isActiveCustomerValid } from '~/utils/customer-validators';
import { CountryPreferenceService } from '~/services/CountryPreferenceService';
import { lookupPostalCode } from '~/utils/postal-lookup';
import { AddressCountrySelect } from './AddressCountrySelect';
import { AddressTextInput } from './AddressTextInput';
import { postcodeLabel, postcodeRequired, regionRequired } from '~/utils/address-rules';
import { loadGuestShippingAddress, saveGuestShippingAddress } from './address-guest-storage';
import { guestRestorePatch } from './guest-restore';
import { noteTypedAddress } from '~/utils/saved-address';
import {
 ValidationErrors,
 isShippingAddressFieldsValid,
 normalizeShippingAddress,
 countryChangeClearPatch,
 postalLookupPatch,
 storedAddressPatch,
 ADDRESS_TEXTS,
 type AddressText,
 validateAddressField,
} from './address-form-utils';

type IProps = {
	shippingAddress: ShippingAddress;
	formApi?: Signal<{ getFormData$?: QRL<() => ShippingAddress> }>;
	isReviewMode?: boolean;
	onUserInteraction$?: QRL<() => void>;
	/** The checkout's form: what is typed here stays when the shopper signs in (utils/saved-address.ts). */
	checkout?: boolean;
};

export default component$<IProps>(({ shippingAddress, formApi, isReviewMode, onUserInteraction$, checkout }) => {
	const appState = useContext(APP_STATE);
	const validationErrors = useSignal<ValidationErrors>({});
	const touchedFields = useSignal<Set<string>>(new Set());
	const isFormValid = useSignal(false);
	const validationTimer = useSignal<number | null>(null);
	
	const localCountryCode = useSignal(shippingAddress.countryCode || '');
	
	const localFormData = useSignal<{
		streetLine1: string;
		streetLine2: string;
		city: string;
		province: string;
		postalCode: string;
	}>({
		streetLine1: shippingAddress.streetLine1 || '',
		streetLine2: shippingAddress.streetLine2 || '',
		city: shippingAddress.city || '',
		province: shippingAddress.province || '',
		postalCode: shippingAddress.postalCode || '',
	});
	
	const dropdownState = useStore({
		pendingCountryCode: '',
		debounceTimer: null as number | null,
		DEBOUNCE_DELAY: 500
	});

	const hasUserInteracted = useSignal(false);
	// Fields the shopper has typed into themselves: a postal lookup must never replace those.
	const userEdited = useStore<Record<string, boolean>>({});
	const postalLookupSeq = useSignal(0);
	// What the last postal lookup wrote, so a country change can blank exactly those values and nothing typed.
	const autofilled = useStore<Partial<Record<'city' | 'province', string>>>({});

	// Not run-once: the qwikloader re-dispatches `qinit` to any element that re-acquires the listener after boot, so
	// this fires again when the payment panel re-renders after PLACE ORDER. guestRestorePatch only ever fills empty
	// fields (+ the remembered country), so a re-run can't blank what the shopper typed.
	useOnDocument('qinit', $(async () => {
		if (appState.customer?.id && appState.customer.id !== CUSTOMER_NOT_DEFINED_ID) return;

		const guestData = await loadGuestShippingAddress();
		if (guestData) {
			const explicitCountryCode = CountryPreferenceService.hasExplicitCountrySelection()
				? CountryPreferenceService.getCountry()
				: undefined;
			const patch = guestRestorePatch(appState.customer, appState.shippingAddress, guestData, explicitCountryCode);
			if (Object.keys(patch.customer).length) appState.customer = { ...appState.customer, ...patch.customer };
			if (Object.keys(patch.shipping).length) appState.shippingAddress = { ...appState.shippingAddress, ...patch.shipping };
			if (patch.shipping.countryCode) localCountryCode.value = patch.shipping.countryCode;
		} else {
			const storedCountry = CountryPreferenceService.getCountry();
			if (storedCountry && storedCountry !== appState.shippingAddress.countryCode) {
				appState.shippingAddress.countryCode = storedCountry;
				localCountryCode.value = storedCountry;
			}
		}
	}));

	// What the stored address held when it was last taken over, field by field.
	const taken = useStore<Record<AddressText, string>>({ ...localFormData.value });
	useTask$(({ track }) => {
		const stored = Object.fromEntries(ADDRESS_TEXTS.map((field) => [field, track(() => shippingAddress[field]) || ''])) as Record<AddressText, string>;
		track(() => shippingAddress.countryCode);

		if (!hasUserInteracted.value) {
			// Only what changed in the stored address. A new country alone brings no new street or postcode, and what was typed since is
			// stored only once the whole address is valid: taking everything over put the old values back under what the fields show (#754).
			const patch = storedAddressPatch(taken, stored);
			Object.assign(taken, stored);
			if (Object.keys(patch).length) localFormData.value = { ...localFormData.value, ...patch };

			if (shippingAddress.countryCode && shippingAddress.countryCode !== localCountryCode.value) {
				localCountryCode.value = shippingAddress.countryCode;
			}
		}
	});

	const validateField$ = $((fieldName: string, value: string, countryCode: string = 'US') => {
		const currentErrors = validationErrors.value;
		const errors = validateAddressField(fieldName, value, countryCode, currentErrors);
		
		if (JSON.stringify(currentErrors) !== JSON.stringify(errors)) {
			validationErrors.value = errors;
		}
	});

	const validateAndSync$ = $(async () => {
		let mergedAddress: ShippingAddress = {
			...shippingAddress,
			...localFormData.value,
		};

		mergedAddress = normalizeShippingAddress(mergedAddress);
		const customerValid = isActiveCustomerValid(appState.customer);
		const addressValid = isShippingAddressFieldsValid(mergedAddress);
		const overallValid = addressValid && customerValid;

		isFormValid.value = overallValid;

		if (overallValid) {
			appState.shippingAddress = { ...mergedAddress };
			await saveGuestShippingAddress(appState.customer, mergedAddress);
		}
	});

	useTask$(({ track }) => {
		track(() => appState.shippingAddress.countryCode);

		const countryCode = appState.shippingAddress.countryCode || 'US';

		const currentTouched = touchedFields.value;
		let needsUpdate = false;

		if (localFormData.value.streetLine1) {
			if (!currentTouched.has('streetLine1')) {
				touchedFields.value = new Set([...currentTouched, 'streetLine1']);
				needsUpdate = true;
			}
			validateField$('streetLine1', localFormData.value.streetLine1, countryCode);
		}

		if (localFormData.value.city) {
			if (!currentTouched.has('city')) {
				touchedFields.value = new Set([...touchedFields.value, 'city']);
				needsUpdate = true;
			}
			validateField$('city', localFormData.value.city, countryCode);
		}

		if (localFormData.value.postalCode) {
			if (!currentTouched.has('postalCode')) {
				touchedFields.value = new Set([...touchedFields.value, 'postalCode']);
				needsUpdate = true;
			}
			validateField$('postalCode', localFormData.value.postalCode, countryCode);
		}

		if (localFormData.value.province) {
			if (!currentTouched.has('province')) {
				touchedFields.value = new Set([...touchedFields.value, 'province']);
				needsUpdate = true;
			}
			validateField$('province', localFormData.value.province, countryCode);
		}

		if (needsUpdate) {
			setTimeout(() => {
				validateAndSync$();
			}, 100);
		}
	});

	const handleFieldBlur$ = $((fieldName: string, value: string) => {
		if (!touchedFields.value.has(fieldName)) {
			touchedFields.value = new Set([...touchedFields.value, fieldName]);
		}
		
		validateField$(fieldName, value, shippingAddress.countryCode || 'US');
		
		if (validationTimer.value) {
			clearTimeout(validationTimer.value);
		}
		validationTimer.value = setTimeout(() => {
			validateAndSync$();
		}, 300) as unknown as number;
	});

	const scheduleSync$ = $(() => {
		// State and postcode count only where the country uses them (#407), so a GB or HK address can sync.
		const country = localCountryCode.value || 'US';
		const hasAllRequiredFields =
			localFormData.value.streetLine1.trim() &&
			localFormData.value.city.trim() &&
			(!regionRequired(country) || localFormData.value.province.trim()) &&
			(!postcodeRequired(country) || localFormData.value.postalCode.trim());

		if (hasAllRequiredFields) {
			if (validationTimer.value) {
				clearTimeout(validationTimer.value);
			}
			validationTimer.value = setTimeout(() => {
				validateAndSync$();
			}, 300) as unknown as number;
		}
	});

	const handleInputChange$ = $((fieldName: string, value: string | boolean) => {
		if (!hasUserInteracted.value && onUserInteraction$) {
			hasUserInteracted.value = true;
			onUserInteraction$();
		}
		
		if (fieldName === 'countryCode') {
			dropdownState.pendingCountryCode = value as string;
			// Saved at once (the address update below stays debounced): checkout entry seeds the country from this preference
			// ~0.6 s after the form shows, and a pick still waiting on the debounce was overwritten by the cart's country (e2e 2026-11-03).
			if (value) CountryPreferenceService.setCountry(value as string);
			
			if (dropdownState.debounceTimer !== null) {
				clearTimeout(dropdownState.debounceTimer);
			}
			
			dropdownState.debounceTimer = setTimeout(() => {
				const finalCountryCode = dropdownState.pendingCountryCode;
				
				if (finalCountryCode && finalCountryCode !== appState.shippingAddress.countryCode) {
					appState.shippingAddress.countryCode = finalCountryCode;
					localCountryCode.value = finalCountryCode;
					
					CountryPreferenceService.setCountry(finalCountryCode);

					const country = appState.availableCountries.find(c => c.code === finalCountryCode);
					if (country) {
						appState.shippingAddress.country = country.name;
					}
					// What was typed since the pick was checked against the old country: once more, now against this one (#754).
					scheduleSync$();
				}
				
				dropdownState.debounceTimer = null;
			}, dropdownState.DEBOUNCE_DELAY) as any;
		} else {
			(localFormData.value as any)[fieldName] = value;
			userEdited[fieldName] = true;
			if (checkout) noteTypedAddress(localFormData.value);
		}

		if (typeof value === 'string' && touchedFields.value.has(fieldName)) {
			const countryCode = fieldName === 'countryCode' ? value as string : (shippingAddress.countryCode || 'US');
			validateField$(fieldName, value, countryCode);
		}

		scheduleSync$();
	});

	// Fills city + state from the postal code. The lookup answers asynchronously, so by the time it lands the shopper
	// may already be in (or have typed into) the very field it wants to fill. Writing the field then does two things at
	// once: the form signal re-renders the <input> with the looked-up value, and that programmatic `value` assignment
	// moves the caret to the end of a field the shopper has just focused/selected, so their next keystroke is appended
	// to the looked-up value instead of replacing it ("NV" typed over a looked-up "NV" became "NVNV"). So the patch skips
	// a focused or shopper-edited field, and the one write that is applied lands on the live <input> in the same tick it
	// is decided on — the re-render that follows assigns an identical value, which leaves the caret/selection alone.
	const runPostalLookup$ = $(async (postalValue: string, countryValue: string) => {
		if (!postalValue || !countryValue) return;
		const seq = ++postalLookupSeq.value;
		const result = await lookupPostalCode(countryValue, postalValue);
		if (seq !== postalLookupSeq.value) return;
		if (!result) return;
		const live = (field: 'city' | 'province') => {
			const el = document.getElementById(field) as HTMLInputElement | null;
			return el ? el.value : localFormData.value[field];
		};
		const patch = postalLookupPatch({
			current: { city: live('city'), province: live('province') },
			userEdited: { city: !!userEdited.city, province: !!userEdited.province },
			focusedField: document.activeElement?.id || null,
			result,
		});
		const fields = Object.keys(patch) as Array<'city' | 'province'>;
		if (fields.length === 0) return;
		for (const field of fields) {
			const el = document.getElementById(field) as HTMLInputElement | null;
			if (el && el.value !== patch[field]) el.value = patch[field]!;
			if (touchedFields.value.has(field)) validateField$(field, patch[field]!, localCountryCode.value || 'US');
		}
		Object.assign(autofilled, patch);
		localFormData.value = { ...localFormData.value, ...patch };
		if (checkout) noteTypedAddress(localFormData.value);
		scheduleSync$();
	});

	const clearForCountry$ = $((country: string) => {
		const live = (field: 'city' | 'province') => {
			const el = document.getElementById(field) as HTMLInputElement | null;
			return el ? el.value : localFormData.value[field];
		};
		const patch = countryChangeClearPatch({ country, current: { city: live('city'), province: live('province') }, autofilled });
		delete autofilled.city;
		delete autofilled.province;
		const fields = Object.keys(patch) as Array<'city' | 'province'>;
		if (fields.length === 0) return;
		for (const field of fields) {
			const el = document.getElementById(field) as HTMLInputElement | null;
			if (el) el.value = '';
			// The synced copy too: once the address was valid it holds the old value, and the task that mirrors it into
			// the form (the checkout never sets hasUserInteracted) would put it straight back when the country lands.
			if (shippingAddress[field]) shippingAddress[field] = '';
		}
		// A blanked required state shows its error now rather than at submit.
		if ('province' in patch) {
			touchedFields.value = new Set([...touchedFields.value, 'province']);
			validateField$('province', '', country);
		}
		localFormData.value = { ...localFormData.value, ...patch };
		if (checkout) noteTypedAddress(localFormData.value);
		scheduleSync$();
	});

	const getFieldClasses = (fieldName: string) => {
		const hasError = touchedFields.value.has(fieldName) && validationErrors.value[fieldName as keyof ValidationErrors];
		const baseClasses ="block w-full px-[14px] py-[11px] pr-10 text-[16px] rounded-[3px] border placeholder:text-[rgba(100,85,65,0.42)] focus:outline-hidden transition-colors duration-200 bg-white";
		const errorClasses = hasError
			?"border-red-300 focus:border-red-500 focus:ring-red-500"
			:"border-[rgba(140,107,58,0.18)] focus:border-[rgba(140,107,58,0.4)] focus:ring-[rgba(140,107,58,0.25)]";
		return `${baseClasses} ${errorClasses}`;
	};

	const getSelectClasses = () => {
		return "block w-full px-[14px] py-[11px] text-[16px] rounded-[3px] border placeholder:text-[rgba(100,85,65,0.42)] focus:outline-hidden border-[rgba(140,107,58,0.18)] focus:border-[rgba(140,107,58,0.4)] focus:ring-[rgba(140,107,58,0.25)] transition-colors duration-200 bg-white appearance-none";
	};

	const getFormData$ = $(() => {
		return {
			...shippingAddress,
			...localFormData.value,
			defaultShippingAddress: true,
			defaultBillingAddress: true,
		};
	});

	if (formApi) {
		formApi.value = { getFormData$: getFormData$ };
	}

	return (
		<div class="space-y-4">
					<div class="grid grid-cols-1 min-[481px]:grid-cols-2 gap-4">
						<div>
							<label for="countryCode" class="sr-only">Country</label>
							<AddressCountrySelect
								id="countryCode"
								value={localCountryCode.value}
								countries={appState.availableCountries}
								class={getSelectClasses()}
								disabled={isReviewMode}
								onChange$={$(async (value: string) => {
									handleInputChange$('countryCode', value);
									await clearForCountry$(value);
									if (localFormData.value.postalCode) {
										runPostalLookup$(localFormData.value.postalCode, value);
									}
								})}
							/>
						</div>

						<div>
							<label for="postalCode" class="sr-only">Postal code</label>
							<AddressTextInput
								fieldName="postalCode"
								id="postalCode"
								value={localFormData.value.postalCode}
								autoComplete="shipping postal-code"
								placeholder={postcodeRequired(localCountryCode.value || 'US') ? postcodeLabel(localCountryCode.value || 'US') : `${postcodeLabel(localCountryCode.value || 'US')} (optional)`}
								class={getFieldClasses('postalCode')}
								inputMode={(localCountryCode.value || 'US') === 'US' ? 'numeric' : 'text'}
								onInput$={handleInputChange$}
								onBlur$={handleFieldBlur$}
								afterBlur$={$((value: string) => runPostalLookup$(value, localCountryCode.value))}
								required={postcodeRequired(localCountryCode.value || 'US')}
								disabled={isReviewMode}
								touched={touchedFields.value.has('postalCode')}
								error={validationErrors.value.postalCode || ''}
								valid={touchedFields.value.has('postalCode') && !validationErrors.value.postalCode && !!(localFormData.value.postalCode)}
							/>
						</div>
					</div>

					<div>
						<label for="streetLine1" class="sr-only">Street address</label>
						<AddressTextInput
							fieldName="streetLine1"
							id="streetLine1"
							value={localFormData.value.streetLine1}
							autoComplete="shipping address-line1"
							placeholder="Street address"
							class={getFieldClasses('streetLine1')}
							onInput$={handleInputChange$}
							onBlur$={handleFieldBlur$}
							required
							disabled={isReviewMode}
							touched={touchedFields.value.has('streetLine1')}
							error={validationErrors.value.streetLine1 || ''}
							valid={touchedFields.value.has('streetLine1') && !validationErrors.value.streetLine1 && !!(localFormData.value.streetLine1)}
						/>
					</div>

					<div>
						<label for="streetLine2" class="sr-only">Apt, suite, unit (optional)</label>
						<AddressTextInput
							fieldName="streetLine2"
							id="streetLine2"
							value={localFormData.value.streetLine2}
							autoComplete="shipping address-line2"
							placeholder="Apt, suite, unit (optional)"
							class={getFieldClasses('streetLine2')}
							onInput$={handleInputChange$}
							disabled={isReviewMode}
						/>
					</div>

					<div class="grid grid-cols-1 min-[481px]:grid-cols-2 gap-4">
						<div>
							<label for="city" class="sr-only">City</label>
							<AddressTextInput
								fieldName="city"
								id="city"
								value={localFormData.value.city}
								autoComplete="shipping address-level2"
								placeholder="City"
								class={getFieldClasses('city')}
								onInput$={handleInputChange$}
								onBlur$={handleFieldBlur$}
								required
								disabled={isReviewMode}
								touched={touchedFields.value.has('city')}
								error={validationErrors.value.city || ''}
								valid={touchedFields.value.has('city') && !validationErrors.value.city && !!(localFormData.value.city)}
							/>
						</div>

						<div>
							<label for="province" class="sr-only">State / Province</label>
							<AddressTextInput
								fieldName="province"
								id="province"
								value={localFormData.value.province}
								autoComplete="shipping address-level1"
								placeholder={regionRequired(localCountryCode.value || 'US') ? 'State / Province' : 'State / Province (optional)'}
								class={getFieldClasses('province')}
								onInput$={handleInputChange$}
								onBlur$={handleFieldBlur$}
								required={regionRequired(localCountryCode.value || 'US')}
								disabled={isReviewMode}
								touched={touchedFields.value.has('province')}
								error={validationErrors.value.province || ''}
								valid={touchedFields.value.has('province') && !validationErrors.value.province && !!(localFormData.value.province)}
							/>
						</div>
					</div>

		</div>
	);
});
