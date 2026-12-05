import { defineConfig } from "mygo-cli";

export default defineConfig({
  name: "ToGo",
  // The identifier is the app's identity on every platform, and it is what the
  // system's credential store files the session token under: change it and
  // every user signs in again.
  identifier: "dev.togo.app",
  version: "0.1.0",
  // `mygo dev` runs devCommand and loads devUrl; `mygo build` runs
  // buildCommand and embeds frontendDist into the app.
  devUrl: "http://localhost:5173",
  devCommand: "bun run dev:web",
  buildCommand: "bun run build:web",
  frontendDist: "dist",
  bindings: "src/mygo.ts",
  out: "build",
  macos: {
    // macOS ends the process of an app that asks for the microphone without
    // saying why, so the usage description is not optional for voice input.
    infoPlist: {
      NSMicrophoneUsageDescription: "ToGo 使用麦克风把你说的话转成待办任务。录音只发送到你自己配置的服务器。",
      // The app is a todo list: it has no business asking for these.
      NSCameraUsageDescription: "ToGo 不使用摄像头。",
    },
  },
});
