// Buildbarn bb-remote-asset pull-through cache for Bazel's Remote Asset API
// (--experimental_remote_downloader, HOME-2495, HOME-2497).
//
// Fetched external blobs are written into NativeLink's hash-verified
// CAS_MAIN_STORE (local PVC + Garage S3 tier) via nativelink-asset:50053,
// while URI->digest mappings live in NativeLink's isolated AC_ASSET_STORE
// (never touching build AC_MAIN_STORE). Completeness checking ensures every
// cached asset reference still exists in CAS before returning its digest.
// CachingFetcher calls assetStore.Put() on FetchBlob cache misses under
// pushAuthorizer, so pushAuthorizer must allow writes for pull-through
// caching to work; Bazel pins checksum.sri and CAS_MAIN_STORE enforces
// verify_size + verify_hash so untrusted clients cannot poison verified assets.
{
  grpcServers: [{
    listenAddresses: [':8981'],
    authenticationPolicy: { allow: {} },
  }],
  global: {
    diagnosticsHttpServer: {
      httpServers: [{
        listenAddresses: [':9980'],
        authenticationPolicy: { allow: {} },
      }],
      enablePrometheus: true,
    },
  },
  contentAddressableStorage: {
    grpc: {
      client: {
        address: 'nativelink-asset.nativelink.svc:50053',
      },
    },
  },
  assetCache: {
    actionCache: {
      completenessChecking: {
        backend: {
          grpc: {
            client: {
              address: 'nativelink-asset.nativelink.svc:50053',
            },
          },
        },
        maximumTotalTreeSizeBytes: 64 * 1024 * 1024,
      },
    },
  },
  fetcher: {
    http: {},
  },
  allowUpdatesForInstances: [''],
  maximumMessageSizeBytes: 16 * 1024 * 1024,
  fetchAuthorizer: { allow: {} },
  pushAuthorizer: { allow: {} },
}
