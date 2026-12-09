# Hợp đồng API cho giao diện Webee Rental

Tài liệu này mô tả API mà giao diện đang dùng và phần còn chờ tích hợp bên ngoài. Kiểu dữ liệu chi tiết nằm ở [src/lib/api/types.ts](src/lib/api/types.ts), danh sách lời gọi ở [src/lib/api/endpoints.ts](src/lib/api/endpoints.ts). Mock trong `src/mocks/` chỉ minh họa hợp đồng, không phải chính sách.

Trạng thái ngày 2026-12-09: backend phục vụ mọi endpoint trong mục 2. Thanh toán trực tuyến (payOS) có code nhưng bật khi triển khai có credential; giao nhận tận nơi chờ cấu hình, xem mục 3.

## 1. Quy ước chung

- Gốc `/api/v1`, xác thực bằng cookie session, CSRF và CORS như `httpapi`.
- Lỗi theo định dạng `{ error: { code, message, fields }, request_id }`. Giao diện hiển thị theo `code`.
- Tiền: `{ "amount": 450000, "currency": "VND" }`, số nguyên. Giao diện không cộng trừ tiền; mọi tổng do backend trả.
- Thời điểm: RFC 3339 UTC. Ngày nghiệp vụ: `YYYY-MM-DD` theo `Asia/Ho_Chi_Minh`.
- Danh sách: `?page=&page_size=`, mặc định 20, tối đa 100, trả `{ items, page, page_size, total }`.
- Enum giữ nguyên giá trị trong package Go (`PENDING_CONFIRMATION`, `NEEDS_INSPECTION`, ...).
- Body có field lạ bị từ chối, nên client không thể tự gửi `customer_id`, giá hay trạng thái.

### Trường `actions`

`BookingDetail.actions`, `BookingItem.actions`, `Complaint.actions`, `Modification.actions`, `Asset.actions`, `FinanceRefund.actions`, `FeeAssessment.actions` liệt kê thao tác người gọi được làm **lúc này**, do backend tính từ trạng thái, quyền và ownership. Giao diện chỉ hiện nút theo danh sách này. Backend vẫn kiểm tra lại khi nhận lệnh.

## 2. Endpoint

Quyền là quyền trong `identity`. "own" là chủ đơn. Truy cập đơn của người khác trả `403 identity.forbidden`.

### Xác thực và tài khoản

| Phương thức, đường dẫn | Màn hình |
|---|---|
| Các route `/auth/*` | Đăng nhập, đăng ký, xác minh email, quên mật khẩu, MFA, bảo mật |
| `POST /auth/mfa/recovery-codes` | Đăng nhập, `{ password, code }`; `code` là mã từ ứng dụng (mã khôi phục bị từ chối). Session phải đã qua MFA (`403 identity.mfa_session_required`); sai mật khẩu `400` field `password`, sai mã `400 identity.invalid_mfa_code`; chưa bật MFA `409 identity.mfa_not_enabled`; chung hạn mức thao tác MFA 10/15 phút/người. Trả `{ recovery_codes }` (10 mã mới, hiện một lần); mã cũ hết hiệu lực (D59) |
| `GET /admin/users/{id}`, `PUT`/`DELETE /admin/users/{id}/roles/{role}` | Người dùng |
| `POST /admin/users/{id}/lock`, `/unlock`, `/mfa-reset` | Người dùng. Tài khoản `CLOSED` (đóng theo yêu cầu, D50) không mở khóa được: `409 identity.account_closed` |
| `GET`/`POST /admin/permission-matrix` | Phân quyền |

### Công khai

| Phương thức, đường dẫn | Mô tả |
|---|---|
| `GET /catalog/categories` | Danh mục kèm số mẫu |
| `GET /catalog/packages` | Gói đang bán; người có `catalog.manage` thấy cả gói ngừng dùng |
| `GET /catalog/offerings` | `q, category, kind, size, color, sort, page`; trả thêm `facets`. Tìm kiếm không phân biệt dấu. Mỗi mẫu có `categories`, danh sách có thứ tự |
| `GET /catalog/offerings/{kind}/{slug}` | Chi tiết, variant, giá theo gói, thành phần bundle |
| `GET /store/info` | Lấy từ biến môi trường `SHOP_*` |
| `GET /store/calendar?from&to&outbound` | Tối đa 62 ngày. `min_date` là ngày đầu tiên còn slot đặt được. `outbound=COURIER` trả các khung giờ giao thay cho slot quầy (thời gian thuê bắt đầu ở cuối khung); chưa nạp khu vực giao nhận thì không có khung nào |
| `GET /store/fulfillment-options` | `STORE`, cộng `COURIER` khi đã nạp khu vực giao nhận (D43). `zones` liệt kê khu vực đang phục vụ với `wards` (`code`, `name`) và phí `outbound_fee`, `return_fee`, `redelivery_fee` |
| `GET /policies/public` | Phần chính sách khách được xem |
| `GET /policies/terms` | Điều khoản thuê đang hiệu lực: `{ terms: { version, title, body } \| null }` (D50) |
| `GET /media/{name}` | Ảnh đã tải lên, cache lâu dài vì tên ngẫu nhiên và file không đổi |
| `POST /availability` | Kiểm tra tham khảo, có giới hạn tần suất theo IP |
| `POST /quotes` | Báo giá đủ các khoản, có giới hạn tần suất theo IP. Có session khách thì tính theo khách đó (lượt coupon, ưu đãi thành viên D60) như lúc đặt; không có hoặc session không hợp lệ thì báo giá như khách vãng lai |

`POST /bookings`, `/availability`, `/quotes` nhận `address` (`recipient_name`, `phone`, `line`, `ward_code`) khi có chiều `COURIER`; thiếu thì `400`, phường ngoài khu vực thì `400 delivery.out_of_service_area`, không có ngoại lệ (D42). Tỉnh lấy theo khu vực của phường.

`Quote` trả riêng tiền thuê, giảm giá, tiền giữ lịch và cách xử lý, tiền bảo đảm, phí từng chiều, `due_to_confirm` (số phải trả để giữ lịch), `due_before_handover` (tổng trước khi nhận hàng), `refundable_total`, `hold_minutes`, `policy_version`.

### Khách hàng

| Phương thức, đường dẫn | Quyền |
|---|---|
| `POST /bookings` (bắt buộc `request_key`, tối đa 64 ký tự) | `booking.create_own`. Khách hàng luôn đặt cho chính mình: body có `customer_id` bị `400 request.invalid_body`. Gửi lại cùng key, kể cả đồng thời, trả về đơn đã tạo. Đã có `max_unpaid_holds` đơn đang giữ hàng chưa thu đồng nào thì trả `409 rentals.too_many_unpaid_holds`; thanh toán, hủy hoặc hết hạn giữ hàng thì đơn đó thôi được tính. Khi đã đăng điều khoản thuê, body phải có `accepted_terms` đúng phiên bản đang hiệu lực: thiếu thì `400 rentals.terms_not_accepted`, sai bản thì `409 rentals.terms_outdated`; `BookingDetail` có `terms_version`, `terms_accepted_at` (D50) |
| `GET /me/bookings?scope=active\|history` | `booking.read_own` |
| `GET /bookings/{id}` | own hoặc `booking.read_all` |
| `GET /bookings/{id}/cancellation-preview?reason=` | own hoặc `booking.cancel_any`. Khách luôn thấy điều khoản của khách; nhân viên truyền `NO_SHOW` hoặc `STAFF_DECISION`. Chạy đúng luật hủy thật, không lưu gì. Thời gian báo trước tính đến ngày nhận sớm nhất đơn từng có, không phải `pickup_at` hiện tại |
| `POST /bookings/{id}/cancel` | `booking.cancel_own`/`_any` |
| `POST /bookings/{id}/reschedule` `{ pickup_date, slot_id, reason }` | `booking.reschedule_own`/`_any`. Không tính phí và không làm giảm phí hủy về sau. Nhân viên bắt buộc `reason` (`400 rentals.reason_required`), đổi được cả đơn `PREPARING` (đơn quay về `CONFIRMED`) và khách nhận email lịch mới; khách chỉ đổi đơn `PENDING_CONFIRMATION`/`CONFIRMED` trước mốc tự đổi |
| `POST /bookings/{id}/modifications` | `booking.modify_own`/`_any`. Xem mục "Sửa đơn" dưới bảng. Trả `201` thay đổi vừa tạo |
| `GET /bookings/{id}/modifications?page&page_size` | own hoặc `booking.read_all`. Các thay đổi của đơn, mới nhất trước |
| `POST /modifications/{id}/quote`, `/confirm` | `booking.modify_own`/`_any`, theo `actions` của thay đổi |
| `POST /modifications/{id}/cancel` `{ note }` | `booking.modify_own`/`_any`. Khách rút yêu cầu đang mở |
| `GET /bookings/{id}/deliveries` | own (`delivery.read_own`) hoặc `delivery.read_all`. Mỗi vận đơn: chiều, trạng thái, khung giờ, mã vận đơn, địa chỉ. Khách không nhận các trường xử lý nội bộ (`attempts`, `actions` rỗng). Nhân viên thấy đủ địa chỉ và SĐT người nhận theo cùng quy tắc D40, ngoài ra chỉ thấy tên, phường và 3 số cuối (D43) |
| `POST /bookings/{id}/delivery-complaints` `{ kind, asset_ids, description, evidence }` | `complaint.create_own` (đơn của mình) hoặc `delivery.manage` (ghi thay khách). Xem mục "Khiếu nại sau khi nhận hàng". Trả `201` với `BookingDetail` |
| `POST /evidence` | Đăng nhập, `complaint.create_own` hoặc `delivery.manage`; 30 lần/giờ/người. Body là chính file ảnh như `POST /admin/media/images`. Trả `201 { name, url, content_type, size }`; đưa `name` vào `evidence` của khiếu nại. Ảnh không gắn vào khiếu nại nào bị xóa sau 7 ngày (D55) |
| `GET /evidence/{name}` | Người tải lên, khách chủ đơn có khiếu nại dùng ảnh, hoặc `delivery.manage`; người khác nhận `404`. `Cache-Control: private, no-store` |
| `GET`/`PUT /me/profile` | Đăng nhập |
| `GET /me/data-export` | Đăng nhập; 5 lần/giờ/người. File JSON (`Content-Disposition: attachment`): `account` (email, họ tên, SĐT), `bookings` (đúng `BookingDetail` khách thấy, kèm `deliveries`), `support`. Không có dữ liệu nội bộ. Có audit `customer.data_exported` (D50) |
| `GET /me/account-closure` | `booking.read_own`. `{ request, blockers }`: yêu cầu đóng tài khoản gần nhất (đang chờ trước) và điều đang chặn một yêu cầu mới (`OPEN_BOOKING`, `MONEY_OPEN`, `OPEN_FEE`, `OPEN_SUPPORT`) |
| `POST /me/account-closure` | `booking.read_own`, chỉ tài khoản khách hàng (`409 identity.not_customer`). Trả `201 ClosureRequest { id, status, requested_at, decided_at, note }`; bị chặn `409 retention.closure_blocked`; đã có yêu cầu chờ `409 retention.closure_open` |
| `POST /me/account-closure/cancel` | Rút yêu cầu đang chờ của mình, `204`; không có thì `404` |
| `GET`/`POST /me/support-requests` | Đăng nhập. `booking_code` phải là đơn của chính khách |

### Vận hành

| Phương thức, đường dẫn | Quyền |
|---|---|
| `GET /bookings?q&status&from&to&page` | `booking.read_all`. Tìm theo SĐT chỉ ra đơn chưa kết thúc hoặc kết thúc chưa quá 30 ngày (trừ admin). Mọi tóm tắt đơn (`customer.phone`) chỉ hiện 3 số cuối, dạng `***567`, khi đơn đã kết thúc quá 30 ngày và tiền đã quyết toán; khách và admin luôn thấy đủ số (D40) |
| `GET /ops/customers?email=` hoặc `?phone=` | `booking.create_any`. Đặt tại quầy (D54): tìm tài khoản customer đang hoạt động theo email chính xác (không phân biệt hoa thường) hoặc SĐT (so 9 số cuối, viết kiểu nào cũng được). Trả `{ items: [{ id, email, full_name, phone }] }`, tối đa 10, `phone` che còn 3 số cuối; không tìm theo một phần chữ, không trả tài khoản nhân viên. Thiếu cả hai: `400` |
| `POST /ops/customers` `{ email, full_name, phone }` | `booking.create_any`. Tạo tài khoản customer cho khách tại quầy: chưa có mật khẩu, chưa xác minh; khách nhận email kích hoạt (link `/reset-password`, 24 giờ, đặt mật khẩu xong thì email được xác minh). Email đã có tài khoản: `409 identity.customer_exists`. Có audit `user.created_at_counter`. Trả `201 { id, email, full_name, phone }` |
| `GET /ops/counter-calendar?from&to&outbound` | `booking.create_any`. Như `GET /store/calendar` nhưng không áp thời gian đặt trước tối thiểu và slot quầy đang diễn ra vẫn được mở tới khi kết thúc |
| `POST /ops/quotes`, `POST /ops/bookings` | `booking.create_any`. Body như `/quotes` và `/bookings` thêm `customer_id` (tài khoản customer đang hoạt động, nếu không `400 rentals.not_a_customer`). Mọi luật của đặt online áp dụng, trừ thời gian đặt trước tối thiểu; được đặt slot quầy đang diễn ra (giờ nhận là đầu slot). `accepted_terms` là bản điều khoản khách đồng ý tại quầy. Hạn mức `max_unpaid_holds`, coupon và `request_key` tính theo khách. Audit `booking.created_on_behalf`; cửa hàng không nhận email đơn mới. `POST /ops/bookings` bắt buộc `request_key`, trả `201 BookingDetail` |
| `POST /bookings/{id}/confirm` | `booking.confirm` |
| `POST /bookings/{id}/start-preparation` | `rental.prepare` |
| `POST /bookings/{id}/allocations/{allocation}/replace` `{ reason }` | `rental.prepare`. Trước bàn giao, đổi tài sản đã giữ sang một tài sản khác cùng size đang `READY` và trống trong khoảng giữ hàng; tài sản cũ được trả ngay trong cùng transaction. Không còn tài sản cùng size: `409 rentals.no_replacement_asset` (đơn giữ nguyên); khi đó đổi size bằng sửa đơn với `store_fault`, đổi lịch hoặc hủy. Allocation của đơn khác: `400 rentals.asset_mismatch`. Sau bàn giao: `409 rentals.invalid_transition`. Trả `BookingDetail` |
| `POST /bookings/{id}/contact-notes` `{ outcome, note }` | `booking.read_all` và `rental.return_receive`. Ghi lần liên hệ khách: `outcome` là `REACHED` hoặc `UNREACHABLE`, `note` tối đa 500 ký tự. Không đổi trạng thái đơn; audit ghi người và kết quả, không ghi nội dung. Đơn đã kết thúc: `409 rentals.contact_closed`. Trả `201` với `ContactNote { id, outcome, note, actor, at }` |
| `POST /bookings/{id}/handover` | `rental.handover` |
| `POST /bookings/{id}/returns` | `rental.return_receive` |
| `POST /bookings/{id}/report-missing` | `rental.return_receive` |
| `POST /bookings/{id}/confirm-lost` | `rental.confirm_lost` |
| `POST /bookings/{id}/inspections` | `rental.return_inspect`. Người không có quyền đọc đơn (quản lý kho) nhận `204`, không có body |
| `POST /bookings/{id}/fees` | `fee.assess` |
| `POST /bookings/{id}/fees/{fee}/decision` | `fee.approve`, `fee.waive` |
| `POST /bookings/{id}/payments` (có `idempotency_key`, tối đa 64 ký tự) | `payment.record`. `modification_ref` (tùy chọn) thu phần tăng của thay đổi đang chờ thanh toán; thay đổi phải thuộc đơn trong đường dẫn (`400`). Thu đủ phần tăng thì thay đổi được áp dụng ngay (D45) |
| `POST /modifications/{id}/reject` `{ note }` | `booking.modify_any`. Bắt buộc lý do, khách thấy lý do |
| `POST /bookings/{id}/refunds/{refund}/approve`, `/reject` | `refund.approve` |
| `POST /bookings/{id}/refunds/{refund}/payout` | `payment.record` |
| `POST /bookings/{id}/settle` | `refund.create` |
| `POST /bookings/{id}/complete` | `booking.complete` |
| `GET /ops/overview` | `booking.read_all`. `counters.returns_to_book`: vận đơn chiều về cần đặt với hãng (0 với người không có `delivery.read_all`) |
| `GET /ops/schedule?from&to` | `booking.read_all`. `to` là ngày cuối, được tính. Đơn chưa giao hiện `HANDOVER`, đơn đang thuê hiện `RETURN` |
| `GET /ops/alerts` | `booking.read_all` hoặc `inventory.read`. Xem mục 6 |
| `GET /inventory/assets?q&status&page` | `inventory.read` |
| `GET /inventory/assets/{id}/history` | `inventory.read` |
| `POST /inventory/assets/{id}/status` | Theo `actionPermissions` |
| `POST /inventory/assets` | `inventory.manage`. `variant_id` nhận ID hoặc SKU |
| `GET /support-requests`, `POST /support-requests/{id}/replies` | `support.handle` |
| `GET /delivery-complaints` | `delivery.read_all`. Khiếu nại chờ nhân viên (`OPEN`, `ACCEPTED`), cũ nhất trước, mỗi mục kèm `booking` (tóm tắt đơn) |
| `POST /delivery-complaints/{id}/accept` `{ fault, note, collection_date, collection_window_id }` | `delivery.manage`. `fault` là `STORE` hoặc `CARRIER` (lỗi khách thì từ chối). Sai/hỏng bắt buộc khung thu hồi: tạo ngay vận đơn lấy hàng miễn phí. Trả `BookingDetail` |
| `POST /delivery-complaints/{id}/reject` `{ note }` | `delivery.manage`. Bắt buộc ghi chú, khách thấy |
| `POST /delivery-complaints/{id}/replace` `{ note, shipment_code, date, window_id }` | `delivery.manage`. Giao bù miễn phí: giữ tài sản cùng size `READY` đến hết khoảng giữ hàng, ghi đã giao cho shipper với mã vận đơn đã đặt; hết hàng trả `409 inventory.insufficient` (khi đó hoàn tiền) |
| `POST /delivery-complaints/{id}/refund` `{ note }` | `delivery.manage`. Hoàn tiền thuê theo tỷ lệ giá/ngày, làm tròn lên, mỗi món một lần; khoản hoàn chờ duyệt (`refund.approve`) |
| `GET /delivery/tasks?open&to_book&page` | `delivery.read_all`. Vận đơn theo khung giờ; `open=true` (mặc định) chỉ còn vận đơn cần xử lý; `to_book=true` chỉ vận đơn chiều về chưa có mã mà còn `return_shipment_lead` (24 giờ) tới cuối khung lấy (D48). Mỗi vận đơn có `actions` (`RECORD_SHIPMENT`, `MARK_READY`, `RECORD_EVENT`, `CLASSIFY_ATTEMPT`, `CLOSE`, `RECEIVE`, `CONFIRM_CANCELLED`, `RECORD_ITEMS`, `RECORD_FINAL_FEE`), `awaiting_follow_up` (hãng đã ngừng thử), `can_collect_at_store`, và cho nhân viên: `carrier_fee_estimated`, `carrier_fee_final`, `to_book`, `items` (món vận đơn chở: `asset_id`, `asset_code`, `lost`, `damaged`) |
| `POST /delivery/tasks/{id}/shipment` `{ shipment_code }` | `delivery.manage`. Chế độ thủ công (D43): nhân viên tạo vận đơn trên ứng dụng của hãng rồi nhập mã. Chiều giao chỉ khi đơn đã xác nhận |
| `POST /delivery/tasks/{id}/ready` | `delivery.manage`. Kiện đã đóng gói |
| `POST /delivery/tasks/{id}/events` `{ status, fault, gave_up, reason, at }` | `delivery.manage`. Chiều giao: `IN_TRANSIT`, `DELIVERED`, `DELIVERY_FAILED`; chiều về: `PICKUP_CONFIRMED`, `PICKUP_FAILED`, `IN_TRANSIT`. `DELIVERED` bắt đầu thời gian dùng của khách và có thể lùi hạn trả (kéo dài lịch giữ hàng nếu còn trống); `PICKUP_CONFIRMED` chấm dứt nghĩa vụ trả của khách. Lần thất bại có `gave_up` thì vận đơn chờ nhân viên chọn hướng xử lý (D42). `at` không được ở tương lai |
| `POST /delivery/tasks/{id}/classify` `{ attempt_id, fault, reason }` | `delivery.manage`. `fault` là `CUSTOMER`, `STORE` hoặc `CARRIER`; phải phân loại lần thất bại cuối trước khi đóng (`409 delivery.attempt_unclassified`) |
| `POST /delivery/tasks/{id}/close` `{ follow_up, reason, date, window_id }` | `delivery.manage`. Chỉ khi hãng đã ngừng thử. `NEW_SHIPMENT` tạo vận đơn mới miễn phí trong khung `window_id` của ngày `date`; `AT_STORE` chờ khách đến quầy; `END_BOOKING` (chiều giao) kết thúc đơn không giao được: lỗi khách giữ 70% tiền thuê và phí chiều giao, lỗi cửa hàng/hãng hoàn hết, hàng về kiểm tra |
| `POST /delivery/tasks/{id}/collected` | `delivery.manage`. Khách nhận tại quầy kiện hãng không giao được |
| `POST /delivery/tasks/{id}/received` | `delivery.manage`. Kiện chiều về đã đến cửa hàng: tài sản sang kiểm tra, tính phí trễ như trả tại quầy |
| `POST /delivery/tasks/{id}/items` `{ outcome, asset_ids, reason }` | `delivery.manage`. Hãng làm mất (`LOST`) hoặc hỏng (`DAMAGED`) các món của vận đơn (D48); `asset_ids` phải thuộc `items` của vận đơn (`400 rentals.asset_mismatch`), lý do bắt buộc. Món mất: không tính phí cho khách, tài sản `MISSING`, allocation đóng; mất hết thì vận đơn `LOST`; món không còn ở chỗ hãng hoặc đã giải quyết: `409`. Món hỏng: đánh dấu, phí hư hỏng cần bằng chứng hư hỏng mới. Trả vận đơn |
| `POST /delivery/tasks/{id}/final-fee` `{ amount }` | `delivery.manage`. Cước hãng tính thực tế cho vận đơn đã có mã hãng (`409` nếu chưa); ghi lại thì thay số. Không đổi phí khách. Trả vận đơn |
| `POST /delivery/tasks/{id}/cancellation-confirmed` | `delivery.manage`. Hãng đã hủy vận đơn mà cửa hàng yêu cầu hủy khi đơn bị hủy |

#### Sửa đơn (D10, D14, D45)

`POST /bookings/{id}/modifications` nhận `{ changes: [{ line_id, kind, offering_id, variant_id | selections }], package_id, reason, store_fault, quote }`. Không gửi số lượng, giá hay trạng thái. `BookingLine` có `offering_id`, `slug` (mở `GET /catalog/offerings/{kind}/{slug}` để lấy size và tùy chọn) và `choice` (lựa chọn hiện tại). Đổi gói chỉ cần `package_id`; các dòng giữ lựa chọn. Đơn đang thuê chỉ nhận `package_id` dài hơn (gia hạn), khác thì `400 rentals.after_handover_change`. `store_fault` chỉ nhân viên (`400` với khách).

`quote: true` tạo và báo giá trong một transaction: giữ hàng mới đến `hold_expires_at`, trả `QUOTED` hoặc `AWAITING_PAYMENT` (`required_payment` > 0). Nếu hết hàng (`409 inventory.insufficient`), quá hạn tự sửa hoặc đơn đã bàn giao (`403 rentals.self_service_closed`), hết lượt đổi size online (`403 rentals.self_service_size_changes_used`) thì không ghi gì; khách gửi lại với `quote: false` để tạo yêu cầu `REQUESTED` cho cửa hàng báo giá. Đã có thay đổi mở: `409 rentals.modification_open`.

`Modification` gồm trạng thái, `kinds` (`SIZE_EXCHANGE`, `BUNDLE_CHANGE`, `PACKAGE_CHANGE`, `EXTENSION`), người yêu cầu (`Bạn`/`Cửa hàng` với khách), từng dòng trước/sau, gói và hạn trả trước/sau, tiền thuê và tiền bảo đảm trước/sau (`null` khi chưa báo giá), `rent_delta`, `security_delta`, `required_payment`, `paid`, `due_rent`, `due_security` (còn phải thu theo khoản), `hold_expires_at`, `decision_note` (lý do từ chối) và `actions`: `quote`, `record_payment` (nhân viên thu phần chênh), `confirm`, `reject` (nhân viên), `cancel` (khách). Xác nhận khi chưa thu đủ: `409 rentals.insufficient_funds`. `BookingDetail.modification` là thay đổi đang mở (hoặc `null`); `BookingDetail.actions` có `modify` (trước bàn giao) và `extend` (đơn đang thuê) khi người gọi được gửi thay đổi.

#### Tài sản của đơn và liên hệ khách (T02)

`BookingItem` có `allocation_id` và `actions` (`replace_asset`). `allocation_id` chỉ có giá trị khi `actions` không rỗng, tức nhân viên có `rental.prepare` và đơn chưa bàn giao, không có thay đổi mở; còn lại là `null`. `BookingDetail.contact_notes` là các lần liên hệ khách, mới nhất trước (tối đa 20), chỉ có với người có `booking.read_all`; khách nhận mảng rỗng. `BookingDetail.actions` có `note_contact` khi người gọi được ghi liên hệ (đơn chưa kết thúc).

#### Khiếu nại sau khi nhận hàng (D20, D47)

Chỉ đơn giao tận nơi đã được hãng giao, trong `complaint_window` (2 giờ) sau lúc giao; `BookingDetail.actions` có `complain` khi người gọi báo được. `kind`: `MISSING_ITEM`, `WRONG_ITEM`, `DAMAGED_ON_ARRIVAL`; `asset_ids` là tài sản của đơn; `description` bắt buộc; `evidence` là tên ảnh do chính người báo tải lên (`400 rentals.unknown_evidence`), sai/hỏng bắt buộc có (`400 rentals.evidence_required`), tối đa 5. Lỗi: `409 rentals.complaint_window_closed`, `400 rentals.complaint_not_allowed` (nhận tại quầy hoặc chưa giao), `409 rentals.complaint_duplicate` (món đã có khiếu nại đang mở).

`BookingDetail.complaints[]` là `Complaint { id, booking_id, kind, status, items[{ asset_id, asset_code }], description, evidence[] (URL), raised_by (CUSTOMER/STAFF), raised_at, fault, decided_at, decision_note, credit, shipments[{ id, direction, status }], actions }`. `status`: `OPEN`, `REJECTED`, `ACCEPTED`, `RESOLVED_REPLACEMENT`, `RESOLVED_REFUND`. `actions` (chỉ `delivery.manage`): `accept`, `reject` khi `OPEN`; `replace` (còn trước hạn trả), `refund` (còn món chưa hoàn) khi `ACCEPTED`. Vận đơn có `complaint_id` là vận đơn giao bù (`OUTBOUND`) hoặc thu hồi (`RETURN`) của khiếu nại, miễn phí, xử lý bằng các route `/delivery/tasks/{id}/...` như vận đơn thường nhưng không đổi lịch thuê; đóng khi hãng ngừng thử không có hướng `END_BOOKING`.

Đơn giao tận nơi: `POST /bookings/{id}/handover` là lúc giao kiện cho shipper và cần vận đơn chiều giao đã có mã (`409 delivery.shipment_required`). Phí giao lại: `POST /bookings/{id}/fees` với `kind: REDELIVERY`, `task_id`, `attempt_id`; số tiền lấy theo khu vực của đơn, tối đa một khoản mỗi vận đơn.

### Quản trị

| Phương thức, đường dẫn | Quyền |
|---|---|
| `GET /admin/dashboard?range_days=` | `revenue.read` hoặc `policy.manage` |
| `GET /admin/users?q&role&page` | `user.role_manage` |
| `GET /admin/profile-retention?page&page_size` | `customer.profile_erase`. Hồ sơ khách của tài khoản không hoạt động 24 tháng, cũ nhất trước, kèm `blockers` (`OPEN_BOOKING`, `MONEY_OPEN`, `OPEN_FEE`, `OPEN_SUPPORT`); rỗng thì xóa được (D39) |
| `POST /admin/users/{id}/profile-erase` (bắt buộc `reason`) | `customer.profile_erase`. Xóa họ tên và SĐT, cùng địa chỉ/SĐT người nhận phía khách của mọi vận đơn, nội dung ghi chú liên hệ, mô tả và ảnh khiếu nại (D50); trả `204`; còn `blockers` hoặc chưa đủ 24 tháng trả `409 retention.profile_kept`; không có hồ sơ trả `404` |
| `GET /admin/account-closures` | `customer.profile_erase`. Yêu cầu đóng tài khoản đang chờ, cũ nhất trước, kèm `user_id`, `email`, `full_name`, `blockers` hiện tại (D50) |
| `POST /admin/account-closures/{id}/complete` (bắt buộc `reason`) | `customer.profile_erase`. Đóng tài khoản: trạng thái `CLOSED`, thu hồi phiên, xóa dữ liệu cá nhân như trên; `204`. Còn `blockers`: `409 retention.closure_blocked`; đã quyết định: `409 retention.closure_decided` |
| `POST /admin/account-closures/{id}/reject` (bắt buộc `reason`) | `customer.profile_erase`. Khách thấy lý do; `204` |
| `POST /admin/terms` `{ version, title, body, reason }` | `policy.manage`. Đăng phiên bản điều khoản thuê mới và cho hiệu lực (bất biến; phiên bản trùng bị từ chối); `201` (D50) |
| `GET /admin/audit-events?q&result&page` | `audit.read` |
| `GET`/`POST`/`PUT /admin/catalog/items`, `/bundles` | `catalog.manage`. `category_ids` là danh sách có thứ tự, tối đa 10, danh mục đầu tiên hiện trên thẻ sản phẩm |
| `POST /admin/media/images` | `catalog.manage`, 300 lần/giờ/người. Body là chính file ảnh (không multipart). Trả `201 { url, content_type, size }`; đưa `url` vào `images` của món hoặc bộ. Nội dung file quyết định định dạng: chỉ nhận JPEG, PNG, WebP, lỗi `media.unsupported_image`; quá `MEDIA_MAX_BYTES` hoặc quá 50 triệu điểm ảnh trả `media.file_too_large`; file hỏng (thiếu phần cuối, cấu trúc sai) cũng là `media.unsupported_image`. File lưu đã bỏ metadata máy ảnh (EXIF gồm GPS, XMP, IPTC, ghi chú), giữ hướng xoay của JPEG, nên `size` có thể nhỏ hơn file gửi lên. Ảnh không món, bộ hay danh mục nào dùng bị xóa sau 7 ngày kể từ lúc tải lên (D55) |
| `POST`/`PUT /admin/catalog/categories`, `/packages` | `catalog.manage` |
| `GET /admin/policies/active`, `POST /admin/policies` | `policy.manage`. Luật không có trên màn hình (phí chủ động hủy, giao nhận) được giữ nguyên khi xuất bản |
| `GET /admin/store-calendar` | `policy.manage`. Trang Lịch cửa hàng (T11): `slots[]` `{ kind: COUNTER\|DELIVERY, weekday (0 = Chủ nhật), id, start, end }` chỉ đọc (đổi bằng `cmd/policy`); `closures[]` `{ date: YYYY-MM-DD, reason }` từ hôm nay; `recurring_closures[]` `{ date: MM-DD, reason }`; `affected_bookings[]` `{ id, code, status, pickup_at, due_at, on_pickup, on_due }` là đơn mở (chờ xác nhận, đã xác nhận, đang chuẩn bị, đang thuê) có lúc nhận hoặc hạn trả rơi vào ngày nghỉ từ hôm nay, tối đa 200; đơn đang thuê chỉ xét hạn trả |
| `POST /admin/store-calendar/closures` `{ date: YYYY-MM-DD, reason }`, `POST /admin/store-calendar/recurring-closures` `{ date: MM-DD, reason }` | `policy.manage`. `reason` (tối đa 200 ký tự) hiện cho khách trên lịch đặt đơn. Đơn đã đặt giữ lịch (D25); trả `201 { closure, affected_bookings }` gồm các đơn rơi vào ngày vừa thêm. Ngày trước hôm nay `400 calendar.closure_past`, đã nghỉ `409 calendar.already_closed`. Có audit |
| `DELETE /admin/store-calendar/closures/{YYYY-MM-DD}`, `DELETE /admin/store-calendar/recurring-closures/{MM-DD}` (body bắt buộc `reason`) | `policy.manage`. Mở lại ngày đó; `204`. Ngày chưa nghỉ `404 calendar.not_closed`, ngày trước hôm nay `400 calendar.closure_past`. Có audit |
| `GET`/`POST`/`PUT /admin/promotions` | `promotion.manage`. `valid_until` là ngày cuối còn hiệu lực. `MEMBER_DISCOUNT` bắt buộc `min_completed_bookings` (1–1000, số đơn đã hoàn tất tối thiểu, D60), loại khác trả `null`; thiếu thì `400 promotions.campaign_invalid` |
| `GET /admin/tax/profiles` | `revenue.read` hoặc `tax.manage`. Lịch sử hồ sơ thuế, cũ nhất trước (D41) |
| `POST /admin/tax/profiles` | `tax.manage`. `{ version, annual_revenue_threshold, threshold_effective_from, warning_percents, effective_from }`; mốc tăng dần trong 1..99. Phiên bản đầu được bắt đầu trong quá khứ; sau đó phải từ hôm nay (`409 tax.profile_retroactive`); tự đóng phiên bản đang mở. Trả `201` |
| `GET /admin/revenue/year?year=` | `revenue.read`. Mặc định năm hiện tại. `has_profile: false` khi chưa có hồ sơ; `level` `BELOW`/`WARNING`/`EXCEEDED`, `mark` là mốc cao nhất đã chạm, `percent` làm tròn xuống, `pending_bookings` là số đơn đã kết thúc chưa ghi nhận |
| `GET /admin/revenue/report?from&to&group=` | `revenue.read`. `group` `day` (tối đa 366 ngày), `month`, `quarter`, `year`; mỗi dòng là kỳ (ngày đầu kỳ) × nhóm, có `list`, `discount`, `net` |
| `GET /admin/revenue/entries?from&to&category&source&booking&page` | `revenue.read`. Bút toán mới nhất trước; `booking` là mã đơn chính xác |
| `GET /admin/revenue/entries.csv?from&to&category&source&booking` | `revenue.read`. CSV UTF-8 có BOM, tối đa 50.000 dòng (`400 tax.export_too_large`), mỗi lần xuất ghi audit |
| `POST /admin/revenue/entries` | `revenue.record`. Doanh thu ngoài website `{ category, amount, date, channel, note, document_ref }`; ngày tương lai `400 tax.entry_future`, nhóm tiền cọc `400 tax.not_revenue`, chưa có hồ sơ `404 tax.no_profile`. Trả `201` |
| `POST /admin/revenue/entries/{id}/reverse` (bắt buộc `reason`) | `revenue.record`. Chỉ bút toán tay: bút toán đơn thuê `409 tax.entry_not_manual`, đã đảo `409 tax.entry_reversed`. Trả `201` bút toán đảo |
| `GET /admin/finance/cash-flow?from&to` | `revenue.read`. `received`, `refunded` theo phương thức và khoản trong kỳ; `position` là số dư hiện tại trên mọi đơn |
| `GET /admin/finance/reconciliation?from&to` | `revenue.read`. Tối đa 366 ngày. Mỗi mục gồm `items` (tối đa 50) và `total`: `mismatched` (`NOT_RECOGNISED`, `OWED`, `OVERPAID`), `unreconciled`, `attention`, `unrecognised`, `other_charges` |
| `GET /admin/finance/freight?from&to` | `payment.reconcile`. Vận đơn có cước thực tế, khung giờ bắt đầu trong khoảng (tối đa 366 ngày): `items[]` gồm `customer_fee`, `estimated`, `final`, `variance` (thực tế trừ ước tính), `within_tolerance` (trong `fee_tolerance`), `store_cost` (thực tế trừ phí khách); kèm `flagged` (số dòng quá ngưỡng) và `store_cost` (tổng) (D48) |
| `GET /admin/finance/transactions?from&to&kind&reconciled&page` | `revenue.read`. Khoản thu và hoàn đã thành công theo lúc tiền đi; `kind` `PAYMENT`/`REFUND`, `reconciled` `true`/`false` |
| `POST /admin/finance/transactions/{kind}/{id}/reconcile` | `payment.reconcile`. `kind` là `payment` hoặc `refund`; `{ statement_ref, note }`. Chưa thành công `409 payments.not_reconcilable`, đã đối soát `409 payments.already_reconciled`. Trả `201` |
| `POST /admin/finance/reconciliations/{id}/revoke` (bắt buộc `reason`) | `payment.reconcile`. Trả `204`; giao dịch trở lại danh sách chưa đối soát |

## 3. Chưa chạy

| Phần | Hành vi hiện tại | Cần gì để chạy |
|---|---|---|
| Thanh toán trực tuyến | Có code (payOS, mục 4) nhưng tắt khi server chưa có `PAYOS_*`: `online_payment_available: false`, `payment_options` rỗng, `POST /bookings/{id}/payment-sessions` trả `409 payments.gateway_unavailable`, webhook trả `409`. Khách thanh toán tại quầy hoặc chuyển khoản | Đặt `PAYOS_*` và đăng ký webhook khi triển khai |
| Giao nhận tận nơi | Chạy ở chế độ thủ công (D43) khi đã nạp `config/delivery.yaml`; file đã có khu vực và phường (D51) nhưng còn `???` ở địa chỉ cửa hàng nên chưa bật. Không tích hợp hãng vận chuyển (D44). Khiếu nại sau khi nhận (D47), mất/hỏng theo món, cước thực tế và nhắc chiều về (D48) đã chạy | Điền cấu hình rồi chạy `cmd/policy -delivery` |

## 4. Thanh toán trực tuyến

Hosted checkout qua **payOS** (QR chuyển khoản, D57). Trang của cổng là trang payOS; trong `dev:mock` được thay bằng `src/mocks/MockGateway.tsx`, không vào bản production.

1. `GET /store/info`: `online_payment_available: true`, `payment_methods` thêm `GATEWAY`, `payment_channels: ["BANK_QR"]` khi server có `PAYOS_*`. Khi `false`, giao diện quay về hướng dẫn tại cửa hàng theo `payment_instructions`.
2. `GET /bookings/{id}` trả `payment_options: [{ purpose, amount }]` chỉ cho **khách chủ đơn**, khi đơn `PENDING_CONFIRMATION` còn giữ, `CONFIRMED` hoặc `PREPARING`. `RESERVATION` là tiền giữ lịch còn thiếu (chỉ có khi nhỏ hơn toàn bộ), `FULL` là mọi khoản còn phải thu. Khoản đang chờ thanh toán được trừ ra, nên đang có link mở thì mảng có thể rỗng.
3. `POST /bookings/{id}/payment-sessions` `{ purpose, channel, idempotency_key }`, **không nhận số tiền** (field lạ `400`). Chỉ khách chủ đơn (người khác `403`). Trả `201` với session: `{ id, booking_id, booking_code, purpose, channel, amount, status, checkout_url, expires_at }`. Cùng `idempotency_key`, hoặc cùng `purpose` khi link còn mở, trả lại session đó. Lỗi: `409 payments.gateway_unavailable` (tắt), `409 payments.not_payable_online` (trạng thái đơn), `409 rentals.hold_expired` (còn dưới 2 phút giữ), `409 payments.exceeds_outstanding` (không còn gì để trả cho `purpose` này), `409 payments.gateway_failed` (payOS lỗi, thử lại), `409 payments.session_starting` (yêu cầu song song đang tạo link, thử lại), `400` khi `channel` không có trong `payment_channels`.
4. Trình duyệt chuyển sang `checkout_url` (chỉ chấp nhận `http`, `https`). Link hết hạn ở `expires_at`: sau `PAYMENT_SESSION_TTL` (15 phút) và không quá giờ hết giữ của đơn.
5. payOS đưa khách về `/payment/return?session={id}` (kèm tham số riêng của payOS, bị bỏ qua). Trang này gọi `GET /payment-sessions/{id}` mỗi 2 giây đến khi hết `PENDING`. Khách chủ đơn hoặc người có `payment.read` đọc được; người khác `404`. `status`: `PENDING`, `SUCCEEDED`, `EXPIRED` (hết hạn, hủy hoặc tạo link lỗi), `FAILED`.
6. Kết quả thật đến qua `POST /api/v1/webhooks/payments/payos` (không cần session; xác thực bằng chữ ký payOS; rate limit 300/phút/IP). Chữ ký sai `401 payments.invalid_signature`. Đơn không tồn tại, giao dịch không thành công, sai số tiền hoặc sai link đều trả `200` và không ghi gì. Đúng thì ghi khoản thu một lần và tự xác nhận đơn `AUTO` đủ tiền. Job đối soát mỗi phút hỏi payOS cho link webhook bỏ sót hoặc đã quá hạn.

Hoàn tiền không đi qua payOS (không có API hoàn): mọi khoản hoàn là chuyển khoản tay (D32).

## 5. Cách tính trên dashboard

- **Doanh thu ghi nhận**: các khoản thu chưa đảo, trừ tiền bảo đảm và tiền giữ lịch, của đơn đã hoàn tất hoặc đã quyết toán hủy, tính theo ngày nghiệp vụ.
- **Tỷ lệ tài sản đang thuê**: số asset `RENTED` trên số asset còn phục vụ, không tính `RETIRED`.
- **Khách có đơn**: số khách khác nhau có đơn tạo trong kỳ.

Công thức đã chốt (D37). Con số để quản trị xem, không dùng cho khai thuế. Ngưỡng doanh thu năm lấy từ sổ doanh thu (`GET /admin/revenue/year`, D41), không từ con số này.

## 6. Cảnh báo vận hành

Không có khái niệm "nguy cơ thiếu hàng" riêng (chủ sản phẩm chốt 2026-10-31): `POST /availability` chỉ tính asset `READY` là còn hàng (D33), và lúc đặt hệ thống từ chối khi không đủ tài sản. Màn hình cảnh báo gồm đơn trả trễ và đơn bị ảnh hưởng (`OverdueConflicts`), theo yêu cầu cảnh báo xung đột trả trễ trong `AGENTS.md`. `counters.conflicts` là số tài sản đang có đơn sau bị ảnh hưởng.

`GET /ops/alerts` trả `{ overdue, conflicts }`:

- `overdue[]`: `{ booking, overdue_hours, items_out, last_contact }`. Chỉ người có `booking.read_all`.
- `conflicts[]`: `{ kind, overdue_booking, asset_code, item_name, last_contact, endangered[] }`. `kind` là `OVERDUE` (món quá hạn chưa về, đơn sau bắt đầu trong 7 ngày tới) hoặc `LATE_DELIVERY` (giao muộn làm hạn trả lùi vào lịch của đơn sau, D46; hiện ngay khi phát sinh, chưa cần quá hạn). Một tài sản chỉ hiện một lần.
- `endangered[]`: `{ booking, allocation_id, actions, last_contact }`. `actions` có `replace_asset` (và `allocation_id` có giá trị) khi người gọi đổi được tài sản cho đơn đó.
- `last_contact` là lần liên hệ khách mới nhất của đơn hoặc `null`; người chỉ có `inventory.read` luôn nhận `null` và không thấy khách hàng.

Cảnh báo tự biến mất khi món đã về hoặc đơn sau không còn giữ tài sản đó (đã đổi tài sản, đổi lịch hoặc hủy).
