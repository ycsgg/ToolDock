# syntax=docker/dockerfile:1.7
FROM eclipse-temurin:21-jdk-jammy AS jdk

FROM scratch
COPY --from=jdk /opt/java/openjdk/ /
