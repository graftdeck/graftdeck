// Glue: the platform runtime owner agent-device binds a Graftdeck device's commands through.
//
// It follows the Revyl owner (packages/provider-revyl/src/platform-runtime.ts, interaction-operations.ts
// and lifecycle.ts at 496995bc): every operation is an admitted interactor call, an install through
// Graftdeck's upload and session_run, or a classified refusal. The facts start from upstream's
// all-unavailable value (`createUnavailablePlatformRuntimeFacts`) and admit only what Graftdeck's
// tools carry, so a command Graftdeck cannot serve is refused before it is bound.
//
// This module imports agent-device at run time. It is built and type-checked only inside an
// agent-device checkout (scripts/build.sh); the `node --test` suite does not load it.

import { setTimeout as sleep } from 'node:timers/promises';
import { AppError } from '@agent-device/kernel/errors';
import type { DeviceInfo } from '@agent-device/kernel/device';
import {
  PLATFORM_RUNTIME_REASONS,
  sameRuntimeOwner,
  unavailableFact,
  type DeviceBinding,
  type RuntimeFacts,
} from '@agent-device/contracts/platform-runtime';
import type {
  PlatformRuntimeHost,
  PlatformRuntimeOperations,
  PlatformRuntimeOwner,
} from '@agent-device/contracts/platform-runtime-operations';
import type { Interactor, RunnerContext } from '@agent-device/contracts/interactor-types';
import { createUnavailablePlatformRuntimeFacts } from '@agent-device/contracts/platform-runtime-unavailable';
import {
  applicationLifecycleOperationFacts,
  availableApplicationLifecycleOperations,
} from '@agent-device/contracts/application-lifecycle-runtime';
import {
  bindDirectApplicationLifecycle,
  bindProviderApplicationLifecycleInteractor,
} from '@agent-device/contracts/application-lifecycle-interaction';
import { bindAdmittedProviderInteractorOperations } from '@agent-device/contracts/interactor-operation-binding';
import { INTERACTOR_OPERATIONS } from '@agent-device/contracts/interactor-operation-catalog';
import { bindProviderFocusInteractor } from '@agent-device/contracts/focus-runtime';
import { bindProviderScrollInteractor } from '@agent-device/contracts/scroll-runtime';
import { bindProviderTypeTextInteractor } from '@agent-device/contracts/type-text-runtime';
import { bindProviderTouchInteractor } from '@agent-device/contracts/touch-runtime';
import {
  bindProviderScreenshotInteractor,
  defaultCaptureOnly,
} from '@agent-device/contracts/screenshot-runtime';
import { bindProviderSnapshotInteractor } from '@agent-device/contracts/snapshot-runtime';
import { isGraftdeckDevice, parseGraftdeckDeviceId } from './device.ts';
import type { GraftdeckRuntime, GraftdeckRuntimeOwner } from './runtime.ts';

const available = Object.freeze({ available: true } as const);
const unsupportedMode = PLATFORM_RUNTIME_REASONS.unsupportedProviderMode.reason;

/** Every family Graftdeck's tools do not carry, each with why (README "Known gaps"). */
const GRAFTDECK_UNAVAILABLE = {
  appLog: unavailableFact(unsupportedMode, 'Use Graftdeck’s session_app_log; the provider does not stream app logs yet.'),
  apps: unavailableFact(unsupportedMode, 'The provider does not list installed apps yet (Graftdeck’s session_apps does).'),
  appState: unavailableFact(unsupportedMode, 'Graftdeck does not report the foreground app.'),
  network: unavailableFact(unsupportedMode, 'Graftdeck does not expose a network capture to agent-device.'),
  screenRecording: unavailableFact(unsupportedMode, 'The provider does not drive Graftdeck’s session_record yet.'),
  screenshot: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  snapshot: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  viewport: unavailableFact(unsupportedMode, 'A Graftdeck device has its model’s size.'),
  focus: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  gesture: unavailableFact(unsupportedMode, 'The provider sends no gesture plans; use press, longpress and scroll.'),
  scroll: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  typeText: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  touch: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  elementText: unavailableFact(unsupportedMode, 'Graftdeck-owned devices read element text from the captured tree only.'),
  back: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  orientation: unavailableFact(unsupportedMode, 'The provider does not rotate Graftdeck devices yet.'),
  fold: unavailableFact(unsupportedMode, 'The provider does not fold Graftdeck devices.'),
  telephony: unavailableFact(unsupportedMode, 'Graftdeck devices have no telephony events.'),
  tvRemote: unavailableFact(unsupportedMode, 'The provider leases phones and tablets only.'),
  keyboard: unavailableFact(unsupportedMode, 'The provider does not read or dismiss the keyboard.'),
  clipboard: unavailableFact(unsupportedMode, 'The provider does not expose the pasteboard.'),
  systemButton: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  triggerAppEvent: unavailableFact(unsupportedMode, 'Graftdeck does not trigger app events.'),
  settings: unavailableFact(unsupportedMode, 'The provider does not change device settings yet.'),
  readAlert: unavailableFact(unsupportedMode, 'The provider reads alerts from the snapshot only.'),
  awaitAlert: unavailableFact(unsupportedMode, 'The provider reads alerts from the snapshot only.'),
  acceptAlert: unavailableFact(unsupportedMode, 'Press the alert’s button instead.'),
  dismissAlert: unavailableFact(unsupportedMode, 'Press the alert’s button instead.'),
  audioProbeCapture: unavailableFact(unsupportedMode, 'Graftdeck does not expose the audio probe.'),
  audioProbeQuery: unavailableFact(unsupportedMode, 'Graftdeck does not expose the audio probe.'),
  perf: unavailableFact(unsupportedMode, 'Graftdeck does not expose frame, memory or profiler counters.'),
  readiness: unavailableFact(unsupportedMode, 'The Graftdeck session is not live.'),
  shutdown: unavailableFact(unsupportedMode, 'Graftdeck owns the device lifecycle; release the lease instead.'),
} as const;

export type GraftdeckPlatformRuntimeOwnerOptions = Readonly<{
  host: unknown;
  owner: GraftdeckRuntimeOwner;
  runtime: GraftdeckRuntime;
}>;

export function createGraftdeckPlatformRuntimeOwner(
  options: GraftdeckPlatformRuntimeOwnerOptions,
): PlatformRuntimeOwner {
  const host = options.host as PlatformRuntimeHost;
  const { owner, runtime } = options;
  const live = (device: DeviceInfo) => isGraftdeckDevice(device) && runtime.hasLiveSession(device);
  return Object.freeze({
    owner,
    ownsDevice: (device: DeviceInfo) => isGraftdeckDevice(device),
    inspectFacts: async (device: DeviceInfo) => graftdeckFacts(device, owner, live(device)),
    bind: async (request: Parameters<PlatformRuntimeOwner['bind']>[0]) => {
      if (request.intent.kind === 'exact-owner' && !sameRuntimeOwner(request.intent.owner, owner)) {
        throw new AppError('UNSUPPORTED_OPERATION', 'Graftdeck runtime owner identity does not match');
      }
      if (!isGraftdeckDevice(request.device)) {
        throw new AppError('UNSUPPORTED_PLATFORM', 'Graftdeck requires an iOS simulator or Android emulator device identity');
      }
      const isLive = live(request.device);
      if (request.intent.kind !== 'exact-owner' && !isLive) {
        throw new AppError('UNSUPPORTED_OPERATION', 'Graftdeck session is no longer live for the selected device', {
          reason: PLATFORM_RUNTIME_REASONS.providerSessionUnavailable.reason,
        });
      }
      return bindGraftdeckRuntime(host, owner, runtime, request.device, request.scope.signal, isLive);
    },
    shutdown: async () => undefined,
  } as PlatformRuntimeOwner);
}

function graftdeckFacts(
  device: DeviceInfo,
  owner: GraftdeckRuntimeOwner,
  live: boolean,
): RuntimeFacts<PlatformRuntimeOperations> {
  const target = live ? available : unavailableFact(PLATFORM_RUNTIME_REASONS.providerSessionUnavailable.reason);
  const runnerless = unavailableFact(unsupportedMode, 'Graftdeck devices have no local runner, hints or port reverse.');
  const base = createUnavailablePlatformRuntimeFacts(device, owner, {
    ...GRAFTDECK_UNAVAILABLE,
    lifecycle: applicationLifecycleOperationFacts({
      resolveOpenTarget: target,
      prepareApplicationOpen: target,
      openApplication: target,
      applyRuntimeHints: runnerless,
      clearRuntimeHints: runnerless,
      closeApplication: target,
      finalizeApplicationClose: target,
      prepareAppleRunner: runnerless,
      configureProviderPortReverse: runnerless,
    }),
  });
  if (!live) return base;
  const android = parseGraftdeckDeviceId(device.id)?.platform === 'android';
  return Object.freeze({
    ...base,
    operations: Object.freeze({
      ...base.operations,
      ensureReady: available,
      bootTarget: available,
      captureSnapshot: available,
      captureScreenshot: available,
      focusPoint: available,
      typeText: available,
      tapPoint: available,
      longPressPoint: available,
      // Graftdeck's Android tools have no way to empty a field (README "Known gaps").
      fillPoint: android ? unavailableFact(unsupportedMode, 'Press the field, then type.') : available,
      scrollDirection: available,
      back: available,
      home: available,
      deployApp: available,
      materializeAppSource: available,
      deployMaterializedApp: available,
    }),
  }) as RuntimeFacts<PlatformRuntimeOperations>;
}

function bindGraftdeckRuntime(
  host: PlatformRuntimeHost,
  owner: GraftdeckRuntimeOwner,
  runtime: GraftdeckRuntime,
  device: DeviceInfo,
  signal: AbortSignal,
  live: boolean,
): DeviceBinding<PlatformRuntimeOperations> {
  const facts = graftdeckFacts(device, owner, live);
  const resolveInteractor = (runner: RunnerContext) =>
    runtime.getInteractor(device, runner) as unknown as Interactor | undefined;
  const lifecycleBinding = bindProviderApplicationLifecycleInteractor({ device, signal, resolveInteractor });
  const operations = {
    // A leased Graftdeck device is ready for the whole lease (allocation waited for `ready`).
    ensureReady: async () => ({ ...device, booted: true }),
    bootTarget: async () => ({ ...device, booted: true }),
    ...availableApplicationLifecycleOperations(
      bindDirectApplicationLifecycle({
        owner: 'Graftdeck',
        openTargetIdentity: 'bundle-id',
        closeBeforeRelaunch: true,
        binding: lifecycleBinding,
      }),
      facts.operations,
    ),
    ...bindProviderSnapshotInteractor({
      device,
      signal,
      resolveInteractor,
      presentIosAcquisition: host.snapshot.presentIosAcquisition,
    }),
    ...bindProviderScreenshotInteractor({
      device,
      signal,
      resolveInteractor,
      captureCapabilities: defaultCaptureOnly('Graftdeck captures through session_screenshot'),
    }),
    ...bindProviderFocusInteractor({ device, signal, resolveInteractor }),
    ...bindProviderTypeTextInteractor({ device, signal, resolveInteractor }),
    ...bindProviderTouchInteractor({
      device,
      signal,
      resolveInteractor,
      facts: facts.operations,
      pause: async (milliseconds: number) => await sleep(milliseconds, undefined, { signal }),
    }),
    ...bindProviderScrollInteractor({ device, signal, resolveInteractor }),
    ...bindGraftdeckDeployment(host, runtime, device, signal),
    ...bindAdmittedProviderInteractorOperations({
      operations: INTERACTOR_OPERATIONS,
      device,
      signal,
      resolveInteractor,
      facts: facts.operations,
    }),
  } as Partial<PlatformRuntimeOperations>;
  return Object.freeze({
    device,
    owner,
    facts,
    operations: Object.freeze(admittedOperations(facts, operations)),
    [Symbol.asyncDispose]: async () => undefined,
  }) as DeviceBinding<PlatformRuntimeOperations>;
}

/** Only what the facts admitted is bound, as the Revyl owner does (`admittedOperations`). */
function admittedOperations(
  facts: RuntimeFacts<PlatformRuntimeOperations>,
  operations: Partial<PlatformRuntimeOperations>,
): Partial<PlatformRuntimeOperations> {
  const admitted: Record<string, unknown> = {};
  for (const [key, operation] of Object.entries(operations)) {
    if (facts.operations[key as keyof typeof facts.operations]?.available) admitted[key] = operation;
  }
  return admitted as Partial<PlatformRuntimeOperations>;
}

function bindGraftdeckDeployment(
  host: PlatformRuntimeHost,
  runtime: GraftdeckRuntime,
  device: DeviceInfo,
  signal: AbortSignal,
): Pick<PlatformRuntimeOperations, 'deployApp' | 'materializeAppSource' | 'deployMaterializedApp'> {
  return {
    deployApp: async (input) => {
      // Graftdeck installs over an app and keeps its data, so `reinstall` would not give the clean app
      // it promises (the Revyl owner refuses it for the same reason).
      if (input.replaceExisting) {
        throw new AppError('UNSUPPORTED_OPERATION', 'Graftdeck cannot reinstall an app as a clean install.', {
          reason: PLATFORM_RUNTIME_REASONS.unsupportedProviderMode.reason,
          hint: 'Run install to update the build in place, or start a new session for a clean app.',
        });
      }
      return await runtime.installApp(device, '', input.appPath);
    },
    materializeAppSource: async (input) =>
      device.platform === 'apple'
        ? await host.appleDeployment.prepareArtifact(input, { signal })
        : await host.androidDeployment.prepareArtifact(input, { signal }),
    deployMaterializedApp: async ({ artifact }) =>
      await runtime.installApp(device, '', artifact.installablePath),
  } as Pick<PlatformRuntimeOperations, 'deployApp' | 'materializeAppSource' | 'deployMaterializedApp'>;
}
