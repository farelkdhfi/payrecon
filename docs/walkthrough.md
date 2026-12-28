# Walkthrough PayRecon

Dokumen ini buat memahami kode PayRecon sampai bisa dijelasin sendiri. Baca sambil buka file yang disebut, jangan cuma dihafal.

Isinya:

1. [Peta kode](#1-peta-kode)
2. [Alur kode](#2-alur-kode)
3. [Konsep Go yang dipakai](#3-konsep-go-yang-dipakai)
4. [Alasan tiap keputusan](#4-alasan-tiap-keputusan)
5. [15 pertanyaan interview](#5-15-pertanyaan-interview)
6. [Yang belum terbukti](#6-yang-belum-terbukti)

## 1. Peta kode

| Urutan baca | File | Isinya |
|---|---|---|
| 1 | `migrations/00001_init.sql` | Tabel dan semua penjagaan data |
| 2 | `internal/payment/status.go`, `resolve.go` | Aturan status, tanpa database atau HTTP |
| 3 | `internal/service/service.go` | Bikin payment dan idempotency |
| 4 | `internal/service/transition.go` | Satu-satunya tempat status berubah |
| 5 | `internal/service/reconcile.go` | Cek ulang ke Mayar |
| 6 | `internal/service/webhooks.go`, `outbox.go` | Webhook masuk dan event keluar |
| 7 | `internal/worker/worker.go` | Loop di belakang layar |
| 8 | `cmd/payrecon/main.go` | Tempat semuanya disambung |

Arah ketergantungannya: `main` → `httpapi` dan `worker` → `service` → `payment`, `mayar`, `store`. Package `payment` nggak kenal package lain di project ini, jadi aturannya gampang dites.

## 2. Alur kode

### Client bikin payment

1. `authenticate` di `httpapi/payments.go` meng-hash API key, lalu mencari client yang aktif.
2. `create` membaca `Idempotency-Key` dan JSON. Field yang nggak dikenal ditolak.
3. `service.CreatePayment` meng-hash isi request, lalu mencari payment dengan key yang sama. Kalau ada dan hash-nya sama, payment lama dikembalikan. Kalau hash-nya beda, hasilnya 409.
4. Kalau key-nya baru, `insertPayment` menyimpan payment dengan status `creating` **sebelum** Mayar dipanggil.
5. `requestInvoice` memanggil Mayar. Hasilnya menentukan status:
   - Invoice jadi → `pending`.
   - Ditolak jelas (4xx) atau 429 → `failed`.
   - Timeout, 5xx, 409, atau jawaban nggak kebaca → `invoice_unknown`.

Dua request bersamaan bisa sama-sama lolos langkah 3. Yang menentukan pemenangnya adalah unique constraint di langkah 4. Yang kalah membaca payment milik pemenang, dan **cuma pemenang yang memanggil Mayar**.

### Webhook masuk

1. `mayarWebhook` di `httpapi/webhooks.go` mengecek token, menyimpan byte mentahnya, lalu membalas 200.
2. Worker memanggil `ProcessNextWebhook`, yang mengambil satu webhook dan mencari payment-nya.
3. Kalau nggak ketemu, webhook ditandai `unmatched` dan dicoba lagi. Setelah 10 percobaan berhenti, tapi datanya tetap ada.
4. Kalau ketemu, `checkPayment` bertanya ke API Mayar. Isi webhook nggak pernah dipakai buat memutuskan lunas atau belum.

### Worker mengecek ulang

`CheckNextPayment` mengambil satu payment yang `next_check_at`-nya sudah lewat. Lalu `checkPayment`:

- Punya ID invoice → baca invoice itu.
- Belum punya ID → cari lewat email pelanggan, lalu cocokkan ID payment di `extraData`.

`payment.Resolve` menerima jawaban Mayar dan mengembalikan status yang benar. Fungsi ini murni: input sama, output sama.

| Status | Dicek lagi |
|---|---|
| `invoice_unknown` | Tiap 1 menit |
| `pending`, umur sampai 1 jam | Tiap 2 menit |
| `pending`, lebih tua | Tiap 15 menit |
| `expired` | Tiap 1 jam, sampai 24 jam setelah batas bayar |
| `paid`, `failed`, `needs_review` | Nggak dicek otomatis, tapi webhook tetap diproses |

### Status berubah dan client dikabarin

`transition` melakukan tiga hal dalam **satu transaksi**: mengubah status, mencatat riwayat, dan menyimpan event di `outbox_events`. Worker lalu mengirim event itu lewat `DeliverNextEvent`, lengkap dengan signature HMAC. Kalau gagal, dicoba lagi dengan jeda yang makin panjang selama kira-kira sehari.

### Service dimatikan

1. `main` menerima SIGTERM, lalu `ctx` dibatalkan.
2. Server berhenti menerima koneksi baru dan menunggu request yang masih jalan.
3. Worker menyelesaikan item yang sedang dikerjakan dan nggak mengambil item baru.
4. Kalau lewat `SHUTDOWN_TIMEOUT`, sisanya dibatalkan. Baris yang sudah diambil akan bisa diambil lagi setelah 2 menit.

## 3. Konsep Go yang dipakai

**Error adalah nilai.** Go nggak punya `try/catch`. Fungsi mengembalikan `error`, dan pemanggilnya wajib memutuskan mau diapain.

```go
p, err := s.queries.GetPayment(ctx, id)
if err != nil {
    return fmt.Errorf("get payment: %w", err)
}
```

- `%w` membungkus error asli, jadi masih bisa dikenali.
- `errors.Is(err, ErrNotFound)` mengecek apakah itu error tertentu.
- `errors.AsType[*mayar.RateLimitError](err)` mengambil error dengan tipe tertentu, termasuk datanya seperti `RetryAfter`.

**`context.Context`** membawa pembatalan dan batas waktu. Kalau client memutus koneksi, context request-nya batal, dan query yang memakainya ikut berhenti. `context.WithoutCancel` dipakai di `requestInvoice` supaya hasil dari Mayar tetap disimpan walaupun client pergi.

**Goroutine** adalah fungsi yang jalan bersamaan, dan ringan. Di `worker.Run`, tiap job punya goroutine sendiri. `sync.WaitGroup` menunggu semuanya selesai.

**Channel dan `select`.** `httpapi.Serve` memakai `select` buat menunggu mana yang duluan: server error, atau perintah berhenti.

**`errgroup`** di `main` menjalankan server dan worker bersama. Kalau salah satunya mengembalikan error, context-nya batal, jadi yang lain ikut berhenti.

**`defer`** menjalankan sesuatu saat fungsi selesai, lewat jalan mana pun. Contohnya menutup response body.

**Interface kecil.** `Pinger` cuma punya satu method. `*pgxpool.Pool` cocok dengan sendirinya tanpa deklarasi `implements`, dan test bisa memakai versi buatan sendiri.

**Struct dan pointer.** `*string` dipakai buat kolom yang bisa `NULL`: `nil` artinya kosong. Method `func (s *Service)` menerima pointer supaya semua pemanggil memakai objek yang sama.

**Tipe sendiri sebagai pengaman.** `logging.Secret` adalah string yang mencetak `[REDACTED]`. Nilai aslinya cuma keluar lewat `Reveal()`, jadi pemakaiannya gampang dicari.

**Race detector.** `go test -race` mendeteksi dua goroutine yang mengakses memori sama tanpa pengaman. Alat ini **nggak** mendeteksi race di database. Itu tugas test konkuren yang menghitung jumlah baris.

## 4. Alasan tiap keputusan

**Kenapa payment disimpan sebelum memanggil Mayar?** Kalau urutannya dibalik dan aplikasi crash setelah invoice jadi, ada invoice yang bisa dibayar tapi nggak dikenal sistem.

**Kenapa ada `invoice_unknown`?** Timeout cuma berarti jawabannya nggak sampai. Kalau langsung bikin invoice baru, pelanggan bisa punya dua tagihan.

**Kenapa 429 jadi `failed`, bukan dicoba lagi?** Dengan 429, Mayar nggak memproses request-nya, jadi hasilnya jelas. Client langsung tahu dan bisa mulai order baru. Kelemahannya, pelanggan harus klik lagi.

**Kenapa jaga duplikat di database?** Dua proses bisa sama-sama mengecek "belum ada" sebelum salah satunya menyimpan. Constraint dicek database saat menulis, jadi nggak ada celah di antaranya.

**Kenapa PostgreSQL jadi antrean, bukan Redis atau RabbitMQ?** Datanya memang sudah di PostgreSQL, jadi status dan event bisa disimpan dalam satu transaksi. Dengan broker terpisah, salah satunya bisa berhasil sementara yang lain gagal.

**Kenapa pakai lease, bukan menahan lock selama memanggil Mayar?** Transaksi yang terbuka 10 detik menahan koneksi dan lock. Lease cuma memajukan `next_check_at` 2 menit, lalu transaksinya selesai.

**Kenapa webhook dideduplikasi pakai hash?** Dokumentasi Mayar nggak menyebut ID pengiriman. Kalau isinya beda sedikit, webhook memang diproses dua kali, tapi pelunasannya tetap sekali.

**Kenapa API key cukup SHA-256, bukan bcrypt?** bcrypt sengaja lambat buat melindungi password yang gampang ditebak. API key di sini acak dan panjang, jadi nggak bisa ditebak, dan hash cepat bikin tiap request tetap ringan.

**Kenapa uang pakai integer?** Float menyimpan angka secara biner, jadi beberapa nilai nggak bisa persis. Rupiah di sini nggak butuh pecahan, jadi `bigint` cukup.

**Kenapa server Mayar palsu, bukan mock?** Mock mengganti fungsi Go, jadi kode HTTP-nya nggak ikut dites. Server palsu menguji timeout, header, dan JSON sungguhan.

## 5. 15 pertanyaan interview

**1. Project ini menyelesaikan masalah apa?**
Integrasi pembayaran gampang kalau semuanya lancar. Yang sulit itu saat request putus, webhook telat, atau pesan datang dua kali. PayRecon memastikan status payment tetap benar di kondisi itu, dan nggak ada uang masuk yang hilang tanpa jejak.

**2. Gimana idempotency bekerja di sini?**
Client mengirim `Idempotency-Key`. Pasangan client dan key itu unik di database. Kalau key dan isinya sama, payment yang sama dikembalikan. Kalau isinya beda, balasannya 409. Isinya dibandingkan lewat hash dari data yang sudah di-parse, jadi spasi dan urutan field nggak berpengaruh.

**3. Apa yang terjadi kalau 20 request dengan key sama masuk bersamaan?**
Semuanya mencoba insert, tapi unique constraint cuma meloloskan satu. Sisanya kena `ON CONFLICT DO NOTHING` dan membaca payment pemenang. Cuma pemenang yang memanggil Mayar. Ada test yang membuktikan hasilnya 1 payment dan 1 request ke Mayar.

**4. Kenapa nggak cek dulu pakai SELECT, terus INSERT?**
Kodenya memang mencari dulu, tapi cuma buat menangani retry biasa. Itu nggak cukup sebagai pengaman, karena request lain bisa insert di antara SELECT dan INSERT. Yang menjamin tetap constraint.

**5. Apa yang terjadi kalau Mayar timeout saat bikin invoice?**
Statusnya jadi `invoice_unknown`, bukan `failed`. Worker mencari invoice-nya lewat email dan ID payment. Kalau ketemu, statusnya lanjut ke `pending` atau `paid`. Kalau setelah 15 menit Mayar menjawab dan invoice-nya memang nggak ada, baru `failed`. Kalau Mayar sedang mati, statusnya nggak berubah.

**6. Kenapa isi webhook nggak dipercaya?**
Mayar nggak mendokumentasikan signature, jadi pengamannya cuma token di URL. Kalau token bocor, orang bisa mengirim webhook palsu. Makanya webhook cuma jadi tanda "tolong cek payment ini", sedangkan status dan nominal dibaca dari API Mayar.

**7. Gimana mencegah pelunasan dobel?**
Ada dua lapis. Update status memakai `WHERE status = <status lama>`, jadi dari beberapa proses cuma satu yang berhasil. Lapis kedua, unique index di riwayat cuma mengizinkan satu baris `paid` per payment. Kalau kodenya punya bug, transaksinya gagal.

**8. Apa fungsi `FOR UPDATE SKIP LOCKED`?**
Baris yang dipilih dikunci, dan worker lain melewati baris yang terkunci tanpa menunggu. Jadi beberapa worker bisa mengambil pekerjaan berbeda dari tabel yang sama.

**9. Gimana kalau worker crash di tengah kerjaan?**
Saat mengambil baris, worker memajukan waktunya 2 menit. Kalau dia mati, baris itu jatuh tempo lagi setelah 2 menit dan diambil worker lain. Mengulang aman, karena pengecekan dan perubahan status sudah idempotent.

**10. Apa itu outbox pattern, dan kenapa dipakai?**
Status payment ada di database, sedangkan kabar ke client lewat HTTP. Dua hal itu nggak bisa disimpan secara atomik. Jadi event disimpan ke tabel dalam transaksi yang sama dengan perubahan status, lalu dikirim terpisah. Kalau transaksinya batal, event-nya juga nggak ada.

**11. Kenapa bukan exactly-once delivery?**
Kalau client sudah memproses event tapi balasannya hilang, PayRecon nggak bisa tahu, jadi event dikirim lagi. Yang realistis adalah at-least-once, ditambah penerima yang mengabaikan ID event yang sudah pernah diproses.

**12. Gimana client tahu event itu asli?**
Ada signature HMAC-SHA256 dari timestamp dan isi mentahnya, memakai secret khusus client itu. Client menghitung ulang dan membandingkannya dengan perbandingan waktu-konstan. Timestamp ikut ditandatangani supaya request lama yang direkam bisa ditolak.

**13. Apa yang terjadi saat service di-deploy ulang?**
Server berhenti menerima koneksi baru dan menyelesaikan request yang jalan. Worker menyelesaikan item yang sedang dikerjakan. Kalau lewat batas waktu, dibatalkan. Item yang belum selesai diambil lagi setelah lease-nya habis.

**14. Kalau traffic naik 100 kali, apa yang jebol duluan?**
Rate limit Mayar, bukan Go atau PostgreSQL. Dokumentasinya menyebut 50 request per menit per API key. Polling harus dikurangi dan lebih mengandalkan webhook, dan pembatasnya harus dibagi antar-instance karena sekarang masih per proses. Berapa kapasitas pastinya belum pernah diukur.

**15. Apa kelemahan terbesar project ini?**
Belum dites dengan sandbox Mayar asli, jadi perilaku nyatanya bisa beda dari dokumentasi. `needs_review` masih harus diurus manual lewat SQL, belum ada metrics atau alert, dan data pelanggan belum dihapus otomatis.

### Kalau ditanya soal AI

Jawab apa adanya. Lu yang menentukan masalah, batasan, dan aturannya. AI menulis kodenya, lalu lu review. Klaim itu cuma kuat kalau lu memang bisa menjelaskan kodenya, jadi coba latihan ini:

1. Lepas dua lapis pengaman pelunasan satu per satu, lalu jalankan `go test -count=5 ./internal/service` tiap kali:
   - Di `queries/payments.sql`, ganti `status = @from_status` jadi `(status = @from_status OR true)`, lalu jalankan `sqlc generate`. Kenapa test-nya masih lolos?
   - Hapus juga dua unique index `..._paid_once_idx` di `migrations/00001_init.sql`. Sekarang test mana yang gagal, dan kenapa?
   - Kembalikan semuanya dengan `git checkout .` setelah selesai.
2. Ubah `invoice_unknown` jadi `failed` di `requestInvoice`. Skenario apa yang sekarang rusak?
3. Gambar alur dari klik "Bayar" sampai premium aktif tanpa melihat dokumen ini.

## 6. Yang belum terbukti

- Belum pernah jalan dengan sandbox Mayar. Semua test memakai server palsu.
- Sudah tersambung ke Duonear, tapi saklarnya masih mati. Alur penuhnya cuma dites di CI, dengan Mayar palsu.
- Belum pernah di-deploy.
- Belum ada load test, jadi jangan sebut angka performa.
