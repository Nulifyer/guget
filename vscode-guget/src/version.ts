// The version in this repository's package.json. Releases stamp the guget
// version there, so an extension that still has it was built from source.
export const DEVELOPMENT_VERSION = "0.1.0";

const VERSION = /^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z.-]+)?$/;

// Orders two release versions by semantic version precedence, as guget does:
// 2.0.0-rc.2 < 2.0.0-rc.14 < 2.0.0 < 2.0.1. Returns undefined when either is
// not a release version, such as "dev".
export function compareVersions(a: string, b: string): number | undefined {
  const left = VERSION.exec(a);
  const right = VERSION.exec(b);
  if (!left || !right) {
    return undefined;
  }
  for (let i = 1; i <= 3; i++) {
    const order = Number(left[i]) - Number(right[i]);
    if (order !== 0) {
      return Math.sign(order);
    }
  }
  if (left[4] === right[4]) {
    return 0;
  }
  if (!left[4] || !right[4]) {
    return left[4] ? -1 : 1;
  }
  const x = left[4].split(".");
  const y = right[4].split(".");
  for (let i = 0; i < x.length && i < y.length; i++) {
    const order = compareIdentifiers(x[i], y[i]);
    if (order !== 0) {
      return order;
    }
  }
  return Math.sign(x.length - y.length);
}

// Whether going from release version a to b raises the major version.
export function raisesMajor(a: string, b: string): boolean {
  const left = VERSION.exec(a);
  const right = VERSION.exec(b);
  return !!left && !!right && Number(left[1]) < Number(right[1]);
}

// Numeric identifiers order by value and below alphanumeric ones.
function compareIdentifiers(a: string, b: string): number {
  const numericA = /^\d+$/.test(a);
  const numericB = /^\d+$/.test(b);
  if (numericA && numericB) {
    return Math.sign(Number(a) - Number(b));
  }
  if (numericA !== numericB) {
    return numericA ? -1 : 1;
  }
  return a === b ? 0 : a < b ? -1 : 1;
}

// The version in `guget --version` output ("guget 2.0.0"), if it has one.
export function reportedVersion(stdout: string | undefined): string | undefined {
  return /^guget (\S+)/m.exec(stdout ?? "")?.[1];
}
