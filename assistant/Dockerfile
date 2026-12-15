# 构建和运行使用同一 Node 镜像，确保依赖与运行时匹配。
ARG NODE_IMAGE=docker.io/library/node:24-bookworm-slim
FROM ${NODE_IMAGE} AS build
WORKDIR /app
COPY assistant/package*.json ./
RUN npm ci
COPY assistant/tsconfig.json ./
COPY assistant/src ./src
RUN npm run build && npm prune --omit=dev

FROM ${NODE_IMAGE}
WORKDIR /app
RUN install -d -m 0700 -o node -g node /var/lib/rulehub-pi
COPY --from=build /app/package.json ./
COPY --from=build /app/node_modules ./node_modules
COPY --from=build /app/dist ./dist
COPY skills ./skills
ENV RULEHUB_PI_SKILLS_DIR=/app/skills
USER node
EXPOSE 8091
CMD ["node", "dist/index.js"]
