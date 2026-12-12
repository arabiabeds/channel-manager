package juniper

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	jk "github.com/arabiabeds/go-kit/juniper"
)

const stopSaleAction = "http://www.juniper.es/webservice/2007/HotelStopSaleUpdate"

// StopSaleItem closes or opens one room type for date ranges.
type StopSaleItem struct {
	RoomTypeCode int
	Ranges       [][2]string // From, To: YYYY-MM-DD, both inclusive
}

// StopSaleRequest is one HotelStopSaleUpdate call.
type StopSaleRequest struct {
	HotelCode    int
	ContractType string // "" = "Allotment"
	Close        bool
	Items        []StopSaleItem
}

// StopSale writes stop sales through the Juniper JPDM web service.
type StopSale struct {
	cl       *jk.Client
	email    string
	password string
}

// NewStopSale returns a StopSale; httpClient may be nil.
func NewStopSale(url, email, password string, httpClient *http.Client) *StopSale {
	return &StopSale{
		cl:    jk.New(jk.Config{URL: url, Timeout: 60 * time.Second, HTTPClient: httpClient}),
		email: email, password: password,
	}
}

// Update sends the request. Errors never contain the password.
func (c *StopSale) Update(ctx context.Context, req StopSaleRequest) error {
	if len(req.Items) == 0 {
		return errors.New("juniper stop sale: no items")
	}
	ct := req.ContractType
	if ct == "" {
		ct = "Allotment"
	}
	action := "Open"
	if req.Close {
		action = "Close"
	}
	var b strings.Builder
	b.WriteString(`<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns="http://www.juniper.es/webservice/2007/"><soapenv:Header/><soapenv:Body><HotelStopSaleUpdate><HotelStopSaleUpdateRQ Version="1.1" Language="en"><Login Email="`)
	b.WriteString(jk.XMLText(c.email))
	b.WriteString(`" Password="`)
	b.WriteString(jk.XMLText(c.password))
	b.WriteString(`"/><HotelStopSaleUpdateRequest HotelCode="`)
	b.WriteString(strconv.Itoa(req.HotelCode))
	b.WriteString(`" ContractType="`)
	b.WriteString(jk.XMLText(ct))
	b.WriteString(`"><StopSales>`)
	for _, it := range req.Items {
		b.WriteString(`<StopSale Action="` + action + `" SecuredAllotment="false" GuaranteeAllotment="true" ApplyToCheckinDate="false"><RoomTypes><RoomType Code="`)
		b.WriteString(strconv.Itoa(it.RoomTypeCode))
		b.WriteString(`"/></RoomTypes><Dates>`)
		for _, r := range it.Ranges {
			b.WriteString(`<Date From="` + jk.XMLText(r[0]) + `" To="` + jk.XMLText(r[1]) + `"/>`)
		}
		b.WriteString(`</Dates></StopSale>`)
	}
	b.WriteString(`</StopSales></HotelStopSaleUpdateRequest></HotelStopSaleUpdateRQ></HotelStopSaleUpdate></soapenv:Body></soapenv:Envelope>`)

	resp, err := c.cl.Call(ctx, stopSaleAction, []byte(b.String()))
	if err != nil {
		return err
	}
	if err := jk.FindErrors(resp.Body, "hotel stop sale update"); err != nil {
		return err
	}
	if !hasElement(resp.Body, "HotelStopSaleUpdateRS") {
		return errors.New("juniper stop sale: unexpected answer")
	}
	return nil
}

func hasElement(body []byte, local string) bool {
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = false
	for {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local == local {
			return true
		}
	}
}
