export const MEDIA_CHILD_MARKER = 'DIMA_MEDIA_OPTIMIZE_CHILD=1';

export function mediaChildEnvironment(): NodeJS.ProcessEnv {
    return { ...process.env, DIMA_MEDIA_OPTIMIZE_CHILD: '1' };
}
