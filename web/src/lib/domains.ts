// Accept a pasted origin as well as a bare domain. Leave paths and ports intact
// so the API can reject them instead of silently connecting a different address.
export function normalizeDomainName(value: string) {
  return value
    .trim()
    .toLowerCase()
    .replace(/^https?:\/\//, "")
    .replace(/\/+$/, "")
    .replace(/\.$/, "");
}
