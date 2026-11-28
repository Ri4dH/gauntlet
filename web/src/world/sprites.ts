// Loads the generated sprite atlas (web/assets, CC0) as PixiJS textures.
import { Assets, Spritesheet, Texture, TextureSource, type SpritesheetData } from 'pixi.js';
import atlasUrl from '../../assets/atlas.png?url';
import atlasData from '../../assets/atlas.json';

let sheet: Spritesheet | null = null;

export async function loadSprites(): Promise<void> {
  if (sheet) return;
  TextureSource.defaultOptions.scaleMode = 'nearest';
  const tex = await Assets.load<Texture>(atlasUrl);
  tex.source.scaleMode = 'nearest';
  sheet = new Spritesheet(tex, atlasData as unknown as SpritesheetData);
  await sheet.parse();
}

/** tex returns a frame of the atlas (an empty texture if it is missing). */
export function tex(name: string): Texture {
  return sheet?.textures[name] ?? Texture.EMPTY;
}

export type Icon = 'doc' | 'pencil' | 'gear' | 'dots' | 'list' | 'coin' | 'bug' | 'check' | 'cross' | 'bang' | 'vs' | 'handshake'
  | 'briefcase' | 'shrug';

/** stepIcon maps an AttemptProgress kind to its bubble icon. */
export function stepIcon(kind: string): Icon {
  switch (kind) {
    case 'read': case 'search': return 'doc';
    case 'edit': case 'revise': return 'pencil';
    case 'run': case 'test': return 'gear';
    case 'plan': return 'list';
    case 'subcontract': return 'briefcase';
    case 'submit': return 'check';
    default: return 'dots';
  }
}
