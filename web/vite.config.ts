import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { gunzipSync, gzipSync } from 'node:zlib';
import babel from '@rolldown/plugin-babel';
import react, { reactCompilerPreset } from '@vitejs/plugin-react';
import { defineConfig, type Plugin } from 'vite';
import { compression, defineAlgorithm } from 'vite-plugin-compression2';

// swVersion 把当前构建号写进 sw.js 的 CACHE_VERSION。
//
// 浏览器只在 sw.js 内容变化时才更新 Service Worker。版本号写死的话, 发版后旧 SW
// 会继续把上一版的入口 HTML 和静态资源留在缓存里, 导航失败回退时就把修复前的
// 旧代码重新跑起来。产物里的可压缩资源会被压成 .gz 并删掉原文件, 两种形态都处理。
function swVersion(): Plugin {
  return {
    name: 'octopus-sw-version',
    apply: 'build',
    closeBundle() {
      const outDir = path.resolve(import.meta.dirname, '../static/out');
      const read = (file: string) => {
        const buf = readFileSync(file);
        return (file.endsWith('.gz') ? gunzipSync(buf) : buf).toString('utf8');
      };

      const htmlFile = [path.join(outDir, 'index.html.gz'), path.join(outDir, 'index.html')]
        .find((file) => existsSync(file));
      if (!htmlFile) return;

      const matched = read(htmlFile).match(/index-([A-Za-z0-9_-]+)\.js/);
      const buildId = matched ? 'b' + matched[1] : Date.now().toString(36);

      for (const file of [path.join(outDir, 'sw.js'), path.join(outDir, 'sw.js.gz')]) {
        if (!existsSync(file)) continue;
        const source = read(file);
        if (!source.includes('__BUILD_ID__')) continue;
        const content = source.replace('__BUILD_ID__', buildId);
        writeFileSync(file, file.endsWith('.gz') ? gzipSync(Buffer.from(content, 'utf8')) : content);
        console.log('[sw-version] CACHE_VERSION -> ' + buildId);
      }
    },
  };
}

export default defineConfig({
  base: './',
  plugins: [
    react(),
    babel({ presets: [reactCompilerPreset()] }),
    compression({
      algorithms: [defineAlgorithm('gzip', { level: 9 })],
      include: /\.(html|css|js|mjs|json|svg|txt|xml)$/,
      deleteOriginalAssets: true,
    }),
    swVersion(),
  ],
  resolve: {
    alias: {
      '@': path.resolve(import.meta.dirname, './src'),
    },
  },
  build: {
    outDir: path.resolve(import.meta.dirname, '../static/out'),
    emptyOutDir: true,
  },
  server: {
    hmr: process.env.DISABLE_HMR !== 'true',
    watch: process.env.DISABLE_HMR === 'true' ? null : {},
    proxy: {
      '/api': {
        target: process.env.VITE_PROXY_TARGET || 'http://127.0.0.1:8080',
        changeOrigin: false,
      },
    },
  },
});
