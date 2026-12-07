# TripGo. Лабораторная работа 4

Сервис ведёт поездки и маршруты через HTTP и gRPC, запрашивает координаты у Push Service по gRPC, принимает команды из Kafka и публикует событие завершения поездки.

## Запуск

Нужны Go 1.27.1, Make и `tripgoctl` с окружением для ЛР4. Для генерации нужен `protoc` со стандартными include-файлами. Версии Go-плагинов закреплены в `go.mod`.

```sh
tripgoctl environment start
tripgoctl connect
make migrate
make run
```

`tripgoctl connect` обновляет `.env`. Параметры базы, HTTP, опроса координат и OpenTelemetry перечислены в `.env.example`.

| Переменная | Назначение |
| --- | --- |
| `GRPC_ADDR` | Адрес сервера, по умолчанию `:9091` |
| `PUSH_GRPC_ADDR` | Адрес gRPC-заглушки, обязательный |
| `PUSH_REQUEST_TIMEOUT` | Таймаут вызова Push Service, по умолчанию `1s` |
| `BROKER_BROKERS` | Адреса брокеров через запятую, обязательные |
| `TRIP_EVENTS_TOPIC` | По умолчанию `trip.events.v1` |
| `TRIP_COMMANDS_TOPIC` | По умолчанию `trip.commands.v1` |
| `TRIP_COMMANDS_DLQ_TOPIC` | По умолчанию `trip.commands.v1.dlq` |
| `CONSUMER_GROUP` | По умолчанию `trip-service` |

Исходящие пуши используют одно переиспользуемое gRPC-соединение с учебной заглушкой. В логах и счётчике `tripgo.push.requests{code}` видны коды ответа, включая `Unavailable`, `DeadlineExceeded` и `ResourceExhausted`.

## API поездок

Контракты находятся в `contracts/openapi/trip-service.openapi.yaml` и `contracts/proto/trip/v1/trip_service.proto`. HTTP и gRPC используют одни прикладные сценарии.

| gRPC-метод `tripgo.trip.v1.TripService` | HTTP |
| --- | --- |
| `CreateTrip` | `POST /api/v1/trips` |
| `GetTrip` | `GET /api/v1/trips/{tripId}` |
| `FinishTrip` | `POST /api/v1/trips/{tripId}/finish` |
| `AddPosition` | `POST /api/v1/trips/{tripId}/positions` |
| `ListPositions` | `GET /api/v1/trips/{tripId}/positions` |
| `WatchTripPositions` | Подписка gRPC на новые координаты |

Оба метода чтения маршрута возвращают маршрут целиком в одном порядке. Поля `from`, `to` и `limit` из заготовки proto зарезервированы вместе с их номерами.

| Ошибка | gRPC | HTTP |
| --- | --- | --- |
| Валидация | `INVALID_ARGUMENT` | 400 |
| Поездка отсутствует | `NOT_FOUND` | 404 |
| Поездка завершена | `FAILED_PRECONDITION` | 409 |
| Водитель занят | `ALREADY_EXISTS` | 409 |
| Внутренняя ошибка | `INTERNAL` | 500 |

Для gRPC включены health check и reflection. В учебной сети используется plaintext.

```sh
grpcurl -plaintext localhost:9091 list
grpcurl -plaintext -d "{\"trip_id\":\"$TRIP_ID\"}" localhost:9091 tripgo.trip.v1.TripService/GetTrip
grpcurl -plaintext -d "{\"trip_id\":\"$TRIP_ID\"}" localhost:9091 tripgo.trip.v1.TripService/WatchTripPositions
```

Подписка выдаёт координаты, сохранённые после её открытия через любой транспорт. Все подписчики одной поездки получают каждую новую точку, пока в их буфере есть место. У каждого 16 буферизованных точек. При переполнении медленный поток закрывается с `RESOURCE_EXHAUSTED`. Завершение поездки закрывает поток после выдачи буфера с пределом в одну секунду. Подписки также закрываются при разрыве соединения и остановке сервиса. Подписчики хранятся в памяти процесса, поэтому эта версия рассчитана на один экземпляр сервиса для потоковых обновлений.

## Kafka

Формат JSON описан в `contracts/events/README.md`. Топики создаются окружением.

| Топик | Ключ | Сообщение и заголовки |
| --- | --- | --- |
| `trip.events.v1` | `trip_id` | `TripCompletedEvent`. Заголовки `event_type=trip.completed`, `event_id`, `content-type=application/json` |
| `trip.commands.v1` | `driver_id` | `CreateTripCommand`, `content-type=application/json`. Группа `trip-service` |
| `trip.commands.v1.dlq` | Оригинальный ключ | Оригинальное тело и заголовки плюс `dlq.reason`, `dlq.error`, `dlq.original_topic`, `dlq.original_partition`, `dlq.original_offset`, `dlq.occurred_at` |

В каждой партиции команды идут по порядку, одновременно обрабатываются до четырёх партиций. Перед созданием поездки consumer пытается записать `command_id` в `processed_commands`. Внешний ключ проверяется при коммите, поэтому запись inbox, поездка и история статусов входят в одну транзакцию. Дубль подтверждается с результатом `duplicate`. При ошибке обработки запись направляется в DLQ. Оффсет коммитится после создания, обработки дубля или успешной отправки в DLQ. Если запись в DLQ не удалась, consumer оставляет этот оффсет неподтверждённым. При остановке consumer прекращает брать новые команды и даёт текущим завершиться в пределах `SHUTDOWN_TIMEOUT`.

Событие `trip.completed` публикуется после коммита поездки и до ответа клиенту. При сбое процесса между коммитом и публикацией или при недоступности брокера событие может потеряться. Состояние поездки уже сохранено, клиент получает успешный ответ. Ошибка отправки видна в логе и в `tripgo.events.published{result="error"}`.

W3C TraceContext передаётся в gRPC-метаданных и в заголовках Kafka. Спан `publish` несёт `messaging.destination.name`. Обработчик команды извлекает контекст и открывает дочерний спан `consume`, от которого продолжаются SQL-спаны. Среди метрик также есть `tripgo.commands.consumed{result}`, `tripgo.commands.dlq{result}`, `tripgo.consumer.lag{group,topic,partition}` и длительность вызовов gRPC.

## Проверки

```sh
make generate
make lint
make test
make test-integration
```

`make generate` обновляет Go-код по OpenAPI и Protobuf и пересоздаёт моки. Интеграционному набору нужны `DATABASE_URL`, применённые миграции и `BROKER_BROKERS` для сценария с брокером. Этот сценарий создаёт изолированные временные топики и группу. Он проверяет доставку команды до PostgreSQL, дедупликацию, DLQ, коммит оффсета, gRPC-подписку и публикацию события после завершения через HTTP.

Для ручной проверки отправьте валидную команду, её копию и битый JSON в `trip.commands.v1` через Redpanda Console. Смотрите `trip.events.v1` и `trip.commands.v1.dlq` через Console или `rpk topic consume`, а оффсеты группы — через `rpk group describe trip-service`.
