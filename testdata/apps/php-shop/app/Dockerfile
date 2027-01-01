FROM composer:2 AS vendor
WORKDIR /app
COPY composer.json .
RUN composer install --no-dev --no-interaction --ignore-platform-reqs

FROM alpine:3.22
RUN apk add --no-cache php84 php84-ctype php84-curl php84-iconv php84-mbstring php84-openssl php84-pdo_pgsql
WORKDIR /app
COPY --from=vendor /app/vendor vendor
COPY *.php .
CMD ["php84", "-S", "0.0.0.0:8080", "index.php"]
