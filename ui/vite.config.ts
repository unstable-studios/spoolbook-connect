import { cpSync, copyFileSync, mkdirSync, rmSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

import { moduleBuild, moduleDev } from '@prusa/connect-ui/build';

// The bundle root is `dist/`: module.yaml at its top and the entry at
// `dist/ui/index.js`, which module.yaml's `ui.entry` names. scripts/release.sh
// copies `dist/ui` into the release beside the binaries.
//
// A plain function rather than `defineConfig`, as Connect's example modules
// do: `moduleBuild()` is typed against the library's own copy of vite.
const BUNDLE_ROOT = fileURLToPath(new URL('./dist/', import.meta.url));
const MANIFEST = fileURLToPath(new URL('../module.yaml', import.meta.url));
const LOCALES = fileURLToPath(new URL('./src/locales/', import.meta.url));

/** Clears the bundle root, then puts the manifest and the texts in it. */
const bundleManifest = () => ({
  name: 'spoolbook-connect:bundle-manifest',
  buildStart: {
    order: 'pre' as const,
    handler: () => {
      rmSync(BUNDLE_ROOT, { recursive: true, force: true });
      mkdirSync(BUNDLE_ROOT, { recursive: true });
    },
  },
  closeBundle: {
    order: 'post' as const,
    handler: () => {
      copyFileSync(MANIFEST, `${BUNDLE_ROOT}module.yaml`);
      cpSync(LOCALES, `${BUNDLE_ROOT}ui/locales`, { recursive: true });
    },
  },
});

const bundle = moduleBuild({ entry: 'src/index.ts', outDir: 'dist/ui' });

// `pnpm dev` serves the bundle in front of the core PCL_CORE_URL names.
export default ({ command }: { command: 'build' | 'serve' }) =>
  command === 'serve'
    ? moduleDev()
    : { ...bundle, plugins: [...(bundle.plugins ?? []), bundleManifest()] };
