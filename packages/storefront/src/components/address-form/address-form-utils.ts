import { ShippingAddress } from '~/types';
import {
 validateAddress,
 validateCity,
 validatePostalCode,
 validateStateProvince,
} from '~/utils/validation';

export interface ValidationErrors {
 streetLine1?: string;
 city?: string;
 province?: string;
 postalCode?: string;
}

const IN_STATE_MAP: Record<string, string> = {
 maharashtra: 'Maharashtra',
 delhi: 'Delhi',
 karnataka: 'Karnataka',
 'tamil nadu': 'Tamil Nadu',
 'west bengal': 'West Bengal',
 'uttar pradesh': 'Uttar Pradesh',
 gujarat: 'Gujarat',
 rajasthan: 'Rajasthan',
 'madhya pradesh': 'Madhya Pradesh',
 'andhra pradesh': 'Andhra Pradesh',
};

const IN_CITY_MAP: Record<string, string> = {
 mumbai: 'Mumbai',
 delhi: 'Delhi',
 bengaluru: 'Bengaluru',
 bangalore: 'Bengaluru',
 chennai: 'Chennai',
 kolkata: 'Kolkata',
 hyderabad: 'Hyderabad',
};

const capitalizeFirst = (value: string) => value.charAt(0).toUpperCase() + value.slice(1);

export const normalizeShippingAddress = (address: ShippingAddress): ShippingAddress => {
 if (address.countryCode !== 'IN') return address;
 const normalized = { ...address };
 const cityKey = (normalized.city || '').trim().toLowerCase();
 const provinceKey = (normalized.province || '').trim().toLowerCase();

 if (IN_CITY_MAP[cityKey]) normalized.city = IN_CITY_MAP[cityKey];
 else if (normalized.city) normalized.city = capitalizeFirst(normalized.city);

 if (IN_STATE_MAP[provinceKey]) normalized.province = IN_STATE_MAP[provinceKey];
 else if (normalized.province) normalized.province = capitalizeFirst(normalized.province);

 return normalized;
};

export const validateAddressField = (
 fieldName: string,
 value: string,
 countryCode = 'US',
 currentErrors: ValidationErrors,
): ValidationErrors => {
 const errors = { ...currentErrors };

 switch (fieldName) {
  case 'streetLine1': {
   const result = validateAddress(value, 'Street address');
   errors.streetLine1 = result.isValid ? '' : result.message;
   break;
  }
  case 'city': {
   const result = validateCity(value);
   errors.city = result.isValid ? '' : result.message;
   break;
  }
  case 'province': {
   const result = validateStateProvince(value, countryCode, 'State/Province');
   errors.province = result.isValid ? '' : result.message;
   break;
  }
  case 'postalCode': {
   const result = validatePostalCode(value, countryCode);
   errors.postalCode = result.isValid ? '' : result.message;
   break;
  }
 }

 return errors;
};

export const isShippingAddressFieldsValid = (address: ShippingAddress): boolean => {
 const countryCode = address.countryCode || 'US';
 return validateAddress(address.streetLine1 || '', 'Street address').isValid
  && validateCity(address.city || '').isValid
  && validateStateProvince(address.province || '', countryCode, 'State/Province').isValid
  && validatePostalCode(address.postalCode || '', countryCode).isValid;
};

export const ADDRESS_TEXTS = ['streetLine1', 'streetLine2', 'city', 'province', 'postalCode'] as const;
export type AddressText = (typeof ADDRESS_TEXTS)[number];

/** What the form takes over from the stored address: the fields that changed there since the last time and are not empty (#754). */
export const storedAddressPatch = (before: Record<AddressText, string>, now: Record<AddressText, string>): Partial<Record<AddressText, string>> =>
 Object.fromEntries(ADDRESS_TEXTS.filter((field) => now[field] && now[field] !== before[field]).map((field) => [field, now[field]]));

export type PostalLookupField = 'city' | 'province';

/**
 * Which fields a postal-code lookup result may write.
 *
 * A lookup lands asynchronously, so it must not touch a field the shopper is in right now (`focusedField`) or one
 * they have typed into themselves (`userEdited` and non-empty). Empty fields, and fields still holding an earlier
 * lookup or a value loaded from a saved address, are fair game. An empty result value, or one equal to what the
 * field already holds, is never written.
 */
export const postalLookupPatch = (input: {
 current: Record<PostalLookupField, string>;
 userEdited: Record<PostalLookupField, boolean>;
 focusedField: string | null;
 result: Partial<Record<PostalLookupField, string>>;
}): Partial<Record<PostalLookupField, string>> => {
 const patch: Partial<Record<PostalLookupField, string>> = {};
 for (const field of ['city', 'province'] as const) {
  const next = input.result[field];
  if (!next || next === input.current[field]) continue;
  if (input.focusedField === field) continue;
  if (input.current[field] !== '' && input.userEdited[field]) continue;
  patch[field] = next;
 }
 return patch;
};

/**
 * Which fields to blank when the country changes to `country`. A city/state a postal lookup wrote (and still holding
 * exactly what it wrote) came from the old country's postcode, so it goes. Anything the shopper typed stays, except a
 * state that is not a valid region of the new country (typed "TX", then switched to Canada): that one is blanked so
 * the form asks for it again.
 */
export const countryChangeClearPatch = (input: {
 country: string;
 current: Record<PostalLookupField, string>;
 autofilled: Partial<Record<PostalLookupField, string>>;
}): Partial<Record<PostalLookupField, string>> => {
 const patch: Partial<Record<PostalLookupField, string>> = {};
 for (const field of ['city', 'province'] as const) {
  const filled = input.autofilled[field];
  if (filled && input.current[field] === filled) patch[field] = '';
 }
 const province = input.current.province.trim();
 if (province && !validateStateProvince(province, input.country).isValid) patch.province = '';
 return patch;
};
