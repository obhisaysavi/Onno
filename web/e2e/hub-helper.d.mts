export interface HubInstance {
  url: string;
  setupCode: string;
  stop: () => Promise<void>;
}

export function prepareTestEnv(): { tempRootDir: string; binPath: string };
export function cleanupDir(dir: string): void;
export function writeFileInDir(dir: string, name: string, content: string): string;
export function screenshotPath(name: string): string;
export function startHub(binPath: string, tempRootDir: string): Promise<HubInstance>;
