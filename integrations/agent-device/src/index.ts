import type { ProviderAgentDevicePlugin, ProviderPluginHost } from 'agent-device/plugins';
import {
  environmentVariables,
  environmentWithOptions,
  missingHint,
  readGraftdeckConfig,
  type GraftdeckPluginOptions,
} from './config.ts';
import { GRAFTDECK_PROVIDER } from './device.ts';
import { GRAFTDECK_REASONS } from './errors.ts';

export type { GraftdeckPluginOptions } from './config.ts';

/**
 * Graftdeck as an agent-device provider: each lease opens a session on a self-hosted Graftdeck panel
 * (an x86sim iOS simulator or an Android Cuttlefish/Emulator device) and drives it through
 * Graftdeck's MCP device tools. Closing the lease closes the session.
 *
 * The panel address and token come from `options`, with `GRAFTDECK_URL` and `GRAFTDECK_TOKEN` as the
 * fallback, and the optional organization check from `GRAFTDECK_ORG`. Only the variables the plugin
 * still reads from the environment are declared, so a credential passed as an option is not part of
 * the environment the daemon fingerprints (ADR 0034).
 */
function graftdeck(options: GraftdeckPluginOptions = {}): ProviderAgentDevicePlugin {
  const withCredentials = (host: ProviderPluginHost): ProviderPluginHost => {
    const env = environmentWithOptions(host.env, options);
    return env === host.env ? host : { ...host, env };
  };
  const iosBackend = options.iosBackend === undefined ? {} : { iosBackend: options.iosBackend };
  return {
    apiVersion: 3,
    contributes: [
      {
        kind: 'provider',
        provider: GRAFTDECK_PROVIDER,
        credentials: { variables: environmentVariables(options) },
        connection: {
          capabilities: {
            leaseKind: 'direct-device-provider',
            requiresAppAttachment: false,
            requiresRemoteDaemon: false,
            supportsArtifacts: false,
            // A Graftdeck device starts without the app; `install` uploads it to the running session.
            supportsDeferredAppSelection: false,
            supportsDirectPortReverse: false,
            usesCloudWebDriverLease: false,
            holdsCloudDevice: true,
          },
          resolve: async (context) =>
            (await import('./connection.ts')).resolveGraftdeckConnection(
              context.flags as Readonly<Record<string, unknown>>,
              withCredentials(context.host).env,
              iosBackend,
            ),
          verify: async (context) =>
            (await (await import('./connection.ts')).verifyGraftdeckConnection(
              context.flags as Readonly<Record<string, unknown>>,
              withCredentials(context.host).env,
              context.host.clientVersion,
              iosBackend,
            )) as never,
        },
        // No network and no device here: a lease opens the session on its first device command.
        setup: async (host) => {
          const config = readGraftdeckConfig(withCredentials(host).env, iosBackend);
          if (config.kind === 'missing') {
            return {
              dormant: {
                reason: GRAFTDECK_REASONS.missingCredentials,
                message: `The Graftdeck provider needs ${config.variables.join(' and ')}.`,
                hint: missingHint(),
              },
            };
          }
          const { createGraftdeckRuntime } = await import('./runtime.ts');
          const { runtime, platformModule } = createGraftdeckRuntime({
            config: config.config,
            clientVersion: host.clientVersion,
          });
          return { runtime, platformModule } as never;
        },
      },
    ],
  };
}

export { graftdeck as default };
