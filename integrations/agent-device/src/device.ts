import type { DeviceLease } from '@agent-device/contracts/device';
import type { DeviceInfo } from '@agent-device/kernel/device';

export const GRAFTDECK_PROVIDER = 'graftdeck';
/** The service name a device's display name and the connect report carry. */
export const GRAFTDECK_SERVICE = 'Graftdeck';

/** The two device kinds a lease can ask Graftdeck for. */
export type GraftdeckPlatform = 'ios' | 'android';

/** agent-device's lease backends for a phone or tablet, as Revyl and NoMac read them. */
export function platformForLeaseBackend(backend: string): GraftdeckPlatform | undefined {
  if (backend === 'ios-instance') return 'ios';
  if (backend === 'android-instance') return 'android';
  return undefined;
}

/** The Graftdeck engine (`backend` in POST /api/sessions) a platform opens on. */
export function graftdeckBackendFor(platform: GraftdeckPlatform, iosBackend: string): string {
  return platform === 'ios' ? iosBackend : 'android';
}

/**
 * The device a lease got: Graftdeck's model name (`session.device`, e.g. "iPhone 17 Pro" or
 * "Phone") is the name, because `--device` selects by it and connect saves it.
 */
export function buildGraftdeckDevice(
  platform: GraftdeckPlatform,
  lease: Pick<DeviceLease, 'leaseId'>,
  model: string,
): DeviceInfo {
  return {
    platform: platform === 'ios' ? 'apple' : 'android',
    ...(platform === 'ios' ? { appleOs: 'ios' as const } : {}),
    id: graftdeckDeviceId(platform, lease.leaseId),
    name: model || `${GRAFTDECK_SERVICE} ${platform}`,
    kind: platform === 'ios' ? 'simulator' : 'emulator',
    target: 'mobile',
    booted: true,
  } as DeviceInfo;
}

/** Exactly the three segments `graftdeckDeviceId` writes; anything else is not ours. */
export function parseGraftdeckDeviceId(
  value: string,
): { platform: GraftdeckPlatform; leaseId: string } | undefined {
  const parts = value.split(':');
  if (parts.length !== 3) return undefined;
  const [prefix, platform, leaseId] = parts;
  if (prefix !== GRAFTDECK_PROVIDER || !leaseId) return undefined;
  if (platform !== 'ios' && platform !== 'android') return undefined;
  return { platform, leaseId };
}

function graftdeckDeviceId(platform: GraftdeckPlatform, leaseId: string): string {
  return `${GRAFTDECK_PROVIDER}:${platform}:${leaseId}`;
}

/** The device shapes a Graftdeck runtime owns: an id it built, on the shape that id's platform implies. */
export function isGraftdeckDevice(device: DeviceInfo): boolean {
  const parsed = parseGraftdeckDeviceId(device.id);
  if (!parsed || device.target !== 'mobile') return false;
  const shape = device as DeviceInfo & { appleOs?: string; iosPhysicalDeviceBackend?: unknown };
  if (shape.iosPhysicalDeviceBackend !== undefined) return false;
  return parsed.platform === 'ios'
    ? device.platform === 'apple' && shape.appleOs === 'ios' && device.kind === 'simulator'
    : device.platform === 'android' && shape.appleOs === undefined && device.kind === 'emulator';
}

/**
 * Whether a device answers an inventory request's platform. Upstream's `matchesPlatformSelector`
 * (kernel/device) treats `ios` and `apple` as the same family; this is the same rule for the two
 * platforms Graftdeck serves, kept here so the inventory has no runtime import of agent-device.
 */
export function matchesPlatform(device: DeviceInfo, platform: string | undefined): boolean {
  if (platform === undefined) return true;
  if (platform === 'ios' || platform === 'apple') return device.platform === 'apple';
  return device.platform === platform;
}
