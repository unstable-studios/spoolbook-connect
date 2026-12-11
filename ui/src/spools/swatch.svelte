<!--
  A group's color: one color as Connect's swatch, several as a gradient. With
  none known, Connect's swatch says so (a dashed box, named for screen
  readers).
-->
<script lang="ts">
  import { MaterialSwatch } from '@prusa/connect-ui/primitives';

  import type { Swatch } from './group';

  let {
    swatch,
    material,
    multicolor,
  }: { swatch: Swatch; material: string; multicolor: string } = $props();

  const stops = $derived(swatch.colors.join(', '));
</script>

{#if swatch.colors.length > 1}
  <!-- The colors are data, so they reach the DOM through `style`. -->
  <span
    role="img"
    data-part="swatch"
    aria-label={swatch.name ?? multicolor}
    title={swatch.name ?? multicolor}
    class="block size-4 shrink-0 overflow-hidden rounded-sm border border-border"
    style="background-image: linear-gradient(135deg, {stops});"
  ></span>
{:else}
  <MaterialSwatch
    class="size-4"
    material={{
      name: material,
      colorRgba: swatch.colors[0],
      colorName: swatch.name,
    }}
  />
{/if}
